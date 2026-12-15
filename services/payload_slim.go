package services

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type upstreamGzipCtxKey struct{}

func withUpstreamRequestGzip(ctx context.Context) context.Context {
	return context.WithValue(ctx, upstreamGzipCtxKey{}, true)
}

func upstreamRequestGzipEnabled(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(upstreamGzipCtxKey{}).(bool)
	return v
}

func isCLIProxyAPIProvider(provider Provider, targetURL string) bool {
	if provider.UpstreamInfo != nil && strings.EqualFold(strings.TrimSpace(provider.UpstreamInfo.Type), "cliproxyapi") {
		return true
	}
	if strings.HasPrefix(strings.TrimSpace(provider.APIKey), "sk-cpa") {
		return true
	}
	if strings.Contains(targetURL, ":8317") {
		return true
	}
	return false
}

func hasHeaderCaseInsensitive(headers map[string]string, target string) bool {
	for k, v := range headers {
		if strings.EqualFold(k, target) && strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

var gzipBestSpeedPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return w
	},
}

// readHTTPRequestBody reads r.Body with exact pre-allocation when ContentLength
// is known (adding bytes.MinRead slack so bytes.Buffer.ReadFrom does not double
// the slice on final EOF read), saving ~80 MiB peak heap on 32 MiB requests.
func readHTTPRequestBody(r *http.Request) ([]byte, error) {
	if r == nil || r.Body == nil {
		return nil, nil
	}
	if cl := r.ContentLength; cl > 0 && cl <= 128*1024*1024 {
		buf := bytes.NewBuffer(make([]byte, 0, int(cl)+bytes.MinRead))
		if _, err := buf.ReadFrom(r.Body); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}
	return io.ReadAll(r.Body)
}

var lastLargeMemoryReleaseNano atomic.Int64

// maybeReleaseLargePayloadMemory proactively returns free heap spans back to the OS
// after handling multi-megabyte (>= 6 MiB) inline-image requests on low-RAM hosts.
func maybeReleaseLargePayloadMemory(peakBodyBytes int) {
	if peakBodyBytes < 6*1024*1024 {
		return
	}
	now := time.Now().UnixNano()
	prev := lastLargeMemoryReleaseNano.Load()
	if now-prev < int64(3*time.Second) {
		return
	}
	if !lastLargeMemoryReleaseNano.CompareAndSwap(prev, now) {
		return
	}
	go func() {
		runtime.GC()
		debug.FreeOSMemory()
	}()
}

// maybeGzipUpstreamBody compresses body using pooled gzip BestSpeed if body >= 16KiB
// and compression saves at least 8%. Returns compressed slice and true on success.
func maybeGzipUpstreamBody(body []byte) ([]byte, bool) {
	if len(body) < 16*1024 {
		return body, false
	}
	var buf bytes.Buffer
	if len(body) >= 2*1024*1024 {
		buf.Grow(len(body)*3/4 + 512)
	} else {
		buf.Grow(len(body)/2 + 256)
	}
	zw, _ := gzipBestSpeedPool.Get().(*gzip.Writer)
	if zw == nil {
		var err error
		zw, err = gzip.NewWriterLevel(&buf, gzip.BestSpeed)
		if err != nil {
			return body, false
		}
	} else {
		zw.Reset(&buf)
	}
	defer func() {
		zw.Reset(io.Discard)
		gzipBestSpeedPool.Put(zw)
	}()
	if _, err := zw.Write(body); err != nil {
		return body, false
	}
	if err := zw.Close(); err != nil {
		return body, false
	}
	compressed := buf.Bytes()
	if len(compressed) >= len(body)*92/100 {
		return body, false
	}
	return compressed, true
}

type PayloadSlimStats struct {
	TotalFound      int
	CompressedCount int
	CacheHits       int
}

type inlineImageSpan struct {
	uriStart int // index of 'd' in "data:image/..."
	uriEnd   int // index of closing '"'
	b64Start int // index right after ";base64,"
	mimeSub  string
}

type slimCacheEntry struct {
	key     string
	dataURI []byte
	skip    bool
}

type boundedSlimCache struct {
	mu         sync.Mutex
	entries    []slimCacheEntry
	totalBytes int
	maxEntries int
	maxBytes   int
}

var defaultSlimImageCache = &boundedSlimCache{
	maxEntries: 160,              // Supports negative-cache (skip) entries for 50+ image conversations
	maxBytes:   10 * 1024 * 1024, // 10 MiB bounded compressed-URI cache
}

func (c *boundedSlimCache) get(key string) ([]byte, bool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, e := range c.entries {
		if e.key == key {
			if i != len(c.entries)-1 {
				c.entries = append(append(c.entries[:i], c.entries[i+1:]...), e)
			}
			return e.dataURI, e.skip, true
		}
	}
	return nil, false, false
}

func (c *boundedSlimCache) put(key string, val []byte) {
	if len(val) == 0 || len(val) > c.maxBytes/2 {
		return
	}
	copied := make([]byte, len(val))
	copy(copied, val)

	c.mu.Lock()
	defer c.mu.Unlock()
	for i, e := range c.entries {
		if e.key == key {
			c.totalBytes -= len(e.dataURI)
			c.entries = append(c.entries[:i], c.entries[i+1:]...)
			break
		}
	}
	for (len(c.entries) >= c.maxEntries || c.totalBytes+len(copied) > c.maxBytes) && len(c.entries) > 0 {
		c.totalBytes -= len(c.entries[0].dataURI)
		c.entries = c.entries[1:]
	}
	c.entries = append(c.entries, slimCacheEntry{key: key, dataURI: copied})
	c.totalBytes += len(copied)
}

// putSkip caches a 0-byte negative sentinel so transparent PNGs or already-compact
// images in multi-turn conversations are never base64-decoded / RGBA-decoded again.
func (c *boundedSlimCache) putSkip(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, e := range c.entries {
		if e.key == key {
			c.totalBytes -= len(e.dataURI)
			c.entries = append(c.entries[:i], c.entries[i+1:]...)
			break
		}
	}
	for len(c.entries) >= c.maxEntries && len(c.entries) > 0 {
		c.totalBytes -= len(c.entries[0].dataURI)
		c.entries = c.entries[1:]
	}
	c.entries = append(c.entries, slimCacheEntry{key: key, skip: true})
}

var dataImagePrefix = []byte(`"data:image/`)

// slimRequestInlineImages scans large JSON request bodies (>= 300 KiB) for inline
// base64 image data URIs ("image_url" / "url") and normalizes oversized PNG/JPEG
// images to OpenAI/Claude Vision's effective high-detail resolution budget (2048px)
// at high JPEG quality without touching transparent PNGs or small images.
func slimRequestInlineImages(body []byte) ([]byte, PayloadSlimStats) {
	var stats PayloadSlimStats
	if len(body) < 300*1024 || !bytes.Contains(body, dataImagePrefix) {
		return body, stats
	}

	spans := findInlineImageSpans(body)
	stats.TotalFound = len(spans)
	if len(spans) == 0 {
		return body, stats
	}

	lastTurnBoundary := findLastAssistantOrToolBoundary(body)

	replacements := make([][]byte, len(spans))
	anyReplaced := false

	for i, sp := range spans {
		isCurrentTurn := (lastTurnBoundary < 0 && i == len(spans)-1) || (lastTurnBoundary >= 0 && sp.uriStart > lastTurnBoundary)
		hasOriginalDetail := hasNearbyOriginalDetail(body, sp.uriStart, sp.uriEnd)

		maxEdge := 2048
		quality := 82
		minRawBytes := 180 * 1024
		tierTag := "hist"
		if isCurrentTurn {
			quality = 88
			minRawBytes = 320 * 1024
			tierTag = "curr"
			if hasOriginalDetail {
				maxEdge = 2560
				quality = 90
				tierTag = "orig"
			}
		}

		b64Slice := body[sp.b64Start:sp.uriEnd]
		approxRawLen := len(b64Slice) * 3 / 4
		if approxRawLen < minRawBytes {
			continue
		}

		sum := sha256.Sum256(b64Slice)
		cacheKey := tierTag + ":" + hex.EncodeToString(sum[:16])
		if cachedURI, skip, ok := defaultSlimImageCache.get(cacheKey); ok {
			if skip {
				stats.CacheHits++
				continue
			}
			if len(cachedURI) < (sp.uriEnd-sp.uriStart)*82/100 {
				replacements[i] = cachedURI
				anyReplaced = true
				stats.CompressedCount++
				stats.CacheHits++
			}
			continue
		}

		newURI, ok := transcodeInlineImage(b64Slice, sp.mimeSub, minRawBytes, maxEdge, quality)
		if !ok {
			defaultSlimImageCache.putSkip(cacheKey)
			continue
		}
		if len(newURI) >= (sp.uriEnd-sp.uriStart)*82/100 {
			defaultSlimImageCache.putSkip(cacheKey)
			continue
		}
		defaultSlimImageCache.put(cacheKey, newURI)
		replacements[i] = newURI
		anyReplaced = true
		stats.CompressedCount++
	}

	if !anyReplaced {
		return body, stats
	}

	savedEstimate := 0
	for i, sp := range spans {
		if replacements[i] != nil {
			savedEstimate += (sp.uriEnd - sp.uriStart) - len(replacements[i])
		}
	}
	var out bytes.Buffer
	if targetCap := len(body) - savedEstimate + 64; targetCap > 0 {
		out.Grow(targetCap)
	}
	cursor := 0
	for i, sp := range spans {
		if replacements[i] == nil {
			continue
		}
		out.Write(body[cursor:sp.uriStart])
		out.Write(replacements[i])
		cursor = sp.uriEnd
	}
	out.Write(body[cursor:])
	return out.Bytes(), stats
}

func findLastAssistantOrToolBoundary(body []byte) int {
	best := -1
	for _, marker := range [][]byte{
		[]byte(`"role":"assistant"`),
		[]byte(`"role": "assistant"`),
		[]byte(`"type":"function_call"`),
		[]byte(`"type": "function_call"`),
		[]byte(`"type":"reasoning"`),
		[]byte(`"type": "reasoning"`),
	} {
		if idx := bytes.LastIndex(body, marker); idx > best {
			best = idx
		}
	}
	return best
}

func hasNearbyOriginalDetail(body []byte, start, end int) bool {
	lo := start - 120
	if lo < 0 {
		lo = 0
	}
	hi := end + 120
	if hi > len(body) {
		hi = len(body)
	}
	if bytes.Contains(body[lo:start], []byte(`"original"`)) || bytes.Contains(body[end:hi], []byte(`"original"`)) {
		return true
	}
	return false
}

func findInlineImageSpans(body []byte) []inlineImageSpan {
	var spans []inlineImageSpan
	offset := 0
	for offset < len(body) {
		idx := bytes.Index(body[offset:], dataImagePrefix)
		if idx < 0 {
			break
		}
		quotePos := offset + idx
		// Ensure opening quote is not escaped
		if quotePos > 0 && body[quotePos-1] == '\\' {
			offset = quotePos + 1
			continue
		}
		if !isPrecededByImageURLKey(body, quotePos) {
			offset = quotePos + len(dataImagePrefix)
			continue
		}

		uriStart := quotePos + 1 // 'd' in data:image/
		subStart := quotePos + len(dataImagePrefix)
		semiPos := bytes.IndexByte(body[subStart:minInt(len(body), subStart+32)], ';')
		if semiPos <= 0 {
			offset = subStart
			continue
		}
		mimeSub := strings.ToLower(string(body[subStart : subStart+semiPos]))
		if mimeSub != "png" && mimeSub != "jpeg" && mimeSub != "jpg" {
			offset = subStart + semiPos
			continue
		}
		const b64Tag = ";base64,"
		afterSub := subStart + semiPos
		if afterSub+len(b64Tag) >= len(body) || string(body[afterSub:afterSub+len(b64Tag)]) != b64Tag {
			offset = afterSub
			continue
		}
		b64Start := afterSub + len(b64Tag)

		// Scan forward to closing quote while validating base64 characters
		pos := b64Start
		valid := true
		for pos < len(body) {
			ch := body[pos]
			if ch == '"' {
				break
			}
			if (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') ||
				ch == '+' || ch == '/' || ch == '=' || ch == '\r' || ch == '\n' {
				pos++
				continue
			}
			if ch == '\\' && pos+1 < len(body) && body[pos+1] == '/' {
				pos += 2
				continue
			}
			valid = false
			break
		}
		if !valid || pos >= len(body) || pos <= b64Start {
			offset = b64Start
			continue
		}
		spans = append(spans, inlineImageSpan{
			uriStart: uriStart,
			uriEnd:   pos,
			b64Start: b64Start,
			mimeSub:  mimeSub,
		})
		offset = pos + 1
	}
	return spans
}

func isPrecededByImageURLKey(body []byte, quotePos int) bool {
	i := quotePos - 1
	for i >= 0 && (body[i] == ' ' || body[i] == '\t' || body[i] == '\r' || body[i] == '\n') {
		i--
	}
	if i < 0 || body[i] != ':' {
		return false
	}
	i--
	for i >= 0 && (body[i] == ' ' || body[i] == '\t' || body[i] == '\r' || body[i] == '\n') {
		i--
	}
	if i < 4 || body[i] != '"' {
		return false
	}
	keyEnd := i
	keyStart := keyEnd - 1
	for keyStart >= 0 && body[keyStart] != '"' {
		if keyEnd-keyStart > 32 {
			return false
		}
		keyStart--
	}
	if keyStart < 0 {
		return false
	}
	key := strings.ToLower(string(body[keyStart+1 : keyEnd]))
	return key == "image_url" || key == "url"
}

func transcodeInlineImage(b64Slice []byte, mimeSub string, minRawBytes int, maxEdge int, quality int) ([]byte, bool) {
	cleanB64 := b64Slice
	if bytes.Contains(b64Slice, []byte(`\/`)) {
		cleanB64 = bytes.ReplaceAll(b64Slice, []byte(`\/`), []byte(`/`))
	}
	rawBuf := make([]byte, base64.StdEncoding.DecodedLen(len(cleanB64)))
	n, err := base64.StdEncoding.Decode(rawBuf, cleanB64)
	if err != nil || n < minRawBytes {
		return nil, false
	}
	raw := rawBuf[:n]

	var img image.Image
	if mimeSub == "png" {
		img, err = png.Decode(bytes.NewReader(raw))
		if err != nil {
			return nil, false
		}
		if !isImageOpaque(img) {
			return nil, false
		}
	} else {
		if len(raw) <= 450*1024 {
			if cfg, cfgErr := jpeg.DecodeConfig(bytes.NewReader(raw)); cfgErr == nil && cfg.Width <= maxEdge && cfg.Height <= maxEdge {
				return nil, false
			}
		}
		img, err = jpeg.Decode(bytes.NewReader(raw))
		if err != nil {
			return nil, false
		}
	}

	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil, false
	}

	// If already a JPEG within maxEdge and <= 450 KB, avoid unnecessary re-encoding
	if mimeSub != "png" && w <= maxEdge && h <= maxEdge && len(raw) <= 450*1024 {
		return nil, false
	}

	if w > maxEdge || h > maxEdge {
		newW, newH := w, h
		if w >= h {
			newW = maxEdge
			newH = maxInt(1, (h*maxEdge+w/2)/w)
		} else {
			newH = maxEdge
			newW = maxInt(1, (w*maxEdge+h/2)/h)
		}
		img = resizeBilinearRGBA(img, newW, newH)
	}

	var jpgBuf bytes.Buffer
	jpgBuf.Grow(len(raw) / 3)
	if err := jpeg.Encode(&jpgBuf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, false
	}

	const prefix = "data:image/jpeg;base64,"
	encLen := base64.StdEncoding.EncodedLen(jpgBuf.Len())
	out := make([]byte, len(prefix)+encLen)
	copy(out, prefix)
	base64.StdEncoding.Encode(out[len(prefix):], jpgBuf.Bytes())
	return out, true
}

func isImageOpaque(img image.Image) bool {
	type opaquer interface {
		Opaque() bool
	}
	if o, ok := img.(opaquer); ok {
		return o.Opaque()
	}
	b := img.Bounds()
	stepX := maxInt(1, b.Dx()/64)
	stepY := maxInt(1, b.Dy()/64)
	for y := b.Min.Y; y < b.Max.Y; y += stepY {
		for x := b.Min.X; x < b.Max.X; x += stepX {
			_, _, _, a := img.At(x, y).RGBA()
			if a != 0xffff {
				return false
			}
		}
	}
	return true
}

func resizeBilinearRGBA(src image.Image, dstW, dstH int) *image.RGBA {
	sb := src.Bounds()
	srcW, srcH := sb.Dx(), sb.Dy()
	var srcRGBA *image.RGBA
	if r, ok := src.(*image.RGBA); ok && sb.Min.X == 0 && sb.Min.Y == 0 {
		srcRGBA = r
	} else {
		srcRGBA = image.NewRGBA(image.Rect(0, 0, srcW, srcH))
		draw.Draw(srcRGBA, srcRGBA.Bounds(), src, sb.Min, draw.Src)
	}

	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	srcPix := srcRGBA.Pix
	srcStride := srcRGBA.Stride
	dstPix := dst.Pix
	dstStride := dst.Stride

	// Fixed-point 16.16 bilinear interpolation
	scaleX := (srcW << 16) / dstW
	scaleY := (srcH << 16) / dstH

	for dy := 0; dy < dstH; dy++ {
		syFixed := dy*scaleY + (scaleY >> 1) - 32768
		if syFixed < 0 {
			syFixed = 0
		}
		y0 := syFixed >> 16
		fy := uint32(syFixed & 0xffff)
		y1 := y0 + 1
		if y0 >= srcH {
			y0 = srcH - 1
		}
		if y1 >= srcH {
			y1 = srcH - 1
		}
		ify := 65536 - fy
		row0 := y0 * srcStride
		row1 := y1 * srcStride
		dRow := dy * dstStride

		for dx := 0; dx < dstW; dx++ {
			sxFixed := dx*scaleX + (scaleX >> 1) - 32768
			if sxFixed < 0 {
				sxFixed = 0
			}
			x0 := sxFixed >> 16
			fx := uint32(sxFixed & 0xffff)
			x1 := x0 + 1
			if x0 >= srcW {
				x0 = srcW - 1
			}
			if x1 >= srcW {
				x1 = srcW - 1
			}
			ifx := 65536 - fx

			i00 := row0 + x0*4
			i10 := row0 + x1*4
			i01 := row1 + x0*4
			i11 := row1 + x1*4

			w00 := (ifx * ify) >> 16
			w10 := (fx * ify) >> 16
			w01 := (ifx * fy) >> 16
			w11 := (fx * fy) >> 16

			di := dRow + dx*4
			dstPix[di+0] = uint8((uint32(srcPix[i00+0])*w00 + uint32(srcPix[i10+0])*w10 + uint32(srcPix[i01+0])*w01 + uint32(srcPix[i11+0])*w11 + 32768) >> 16)
			dstPix[di+1] = uint8((uint32(srcPix[i00+1])*w00 + uint32(srcPix[i10+1])*w10 + uint32(srcPix[i01+1])*w01 + uint32(srcPix[i11+1])*w11 + 32768) >> 16)
			dstPix[di+2] = uint8((uint32(srcPix[i00+2])*w00 + uint32(srcPix[i10+2])*w10 + uint32(srcPix[i01+2])*w01 + uint32(srcPix[i11+2])*w11 + 32768) >> 16)
			dstPix[di+3] = 255
		}
	}
	_ = color.RGBA{}
	return dst
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
