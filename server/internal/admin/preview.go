package admin

import (
	"bytes"
	stdhtml "html"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"

	"hsync/server/internal/apierr"
)

const (
	textPreviewLimit = 2 << 20 // 2 MiB of text served to the preview pane
	thumbMaxPixels   = 320
)

type previewKind int

const (
	previewNone previewKind = iota
	previewImage
	previewPDF
	previewText
	previewMarkdown
	previewAudio
	previewVideo
)

type previewSpec struct {
	mime string
	kind previewKind
}

var previewTypes = map[string]previewSpec{
	".jpg":  {"image/jpeg", previewImage},
	".jpeg": {"image/jpeg", previewImage},
	".png":  {"image/png", previewImage},
	".gif":  {"image/gif", previewImage},
	".webp": {"image/webp", previewImage},
	".bmp":  {"image/bmp", previewImage},
	".svg":  {"image/svg+xml", previewImage},

	".pdf": {"application/pdf", previewPDF},

	".txt":      {"text/plain; charset=utf-8", previewText},
	".md":       {"text/html; charset=utf-8", previewMarkdown},
	".markdown": {"text/html; charset=utf-8", previewMarkdown},
	".log":      {"text/plain; charset=utf-8", previewText},
	".json":     {"text/plain; charset=utf-8", previewText},
	".xml":      {"text/plain; charset=utf-8", previewText},
	".yaml":     {"text/plain; charset=utf-8", previewText},
	".yml":      {"text/plain; charset=utf-8", previewText},
	".toml":     {"text/plain; charset=utf-8", previewText},
	".ini":      {"text/plain; charset=utf-8", previewText},
	".cfg":      {"text/plain; charset=utf-8", previewText},
	".conf":     {"text/plain; charset=utf-8", previewText},
	".csv":      {"text/plain; charset=utf-8", previewText},
	".go":       {"text/plain; charset=utf-8", previewText},
	".js":       {"text/plain; charset=utf-8", previewText},
	".mjs":      {"text/plain; charset=utf-8", previewText},
	".ts":       {"text/plain; charset=utf-8", previewText},
	".jsx":      {"text/plain; charset=utf-8", previewText},
	".tsx":      {"text/plain; charset=utf-8", previewText},
	".css":      {"text/plain; charset=utf-8", previewText},
	".scss":     {"text/plain; charset=utf-8", previewText},
	".html":     {"text/plain; charset=utf-8", previewText},
	".htm":      {"text/plain; charset=utf-8", previewText},
	".sh":       {"text/plain; charset=utf-8", previewText},
	".bash":     {"text/plain; charset=utf-8", previewText},
	".ps1":      {"text/plain; charset=utf-8", previewText},
	".py":       {"text/plain; charset=utf-8", previewText},
	".java":     {"text/plain; charset=utf-8", previewText},
	".kt":       {"text/plain; charset=utf-8", previewText},
	".c":        {"text/plain; charset=utf-8", previewText},
	".h":        {"text/plain; charset=utf-8", previewText},
	".cpp":      {"text/plain; charset=utf-8", previewText},
	".hpp":      {"text/plain; charset=utf-8", previewText},
	".cs":       {"text/plain; charset=utf-8", previewText},
	".rs":       {"text/plain; charset=utf-8", previewText},
	".rb":       {"text/plain; charset=utf-8", previewText},
	".php":      {"text/plain; charset=utf-8", previewText},
	".sql":      {"text/plain; charset=utf-8", previewText},
	".bat":      {"text/plain; charset=utf-8", previewText},
	".cmd":      {"text/plain; charset=utf-8", previewText},

	".mp3":  {"audio/mpeg", previewAudio},
	".wav":  {"audio/wav", previewAudio},
	".ogg":  {"audio/ogg", previewAudio},
	".oga":  {"audio/ogg", previewAudio},
	".m4a":  {"audio/mp4", previewAudio},
	".flac": {"audio/flac", previewAudio},
	".aac":  {"audio/aac", previewAudio},
	".opus": {"audio/opus", previewAudio},

	".mp4":  {"video/mp4", previewVideo},
	".webm": {"video/webm", previewVideo},
	".ogv":  {"video/ogg", previewVideo},
	".mov":  {"video/quicktime", previewVideo},
	".m4v":  {"video/x-m4v", previewVideo},
}

func previewSpecFor(name string) previewSpec {
	return previewTypes[strings.ToLower(path.Ext(name))]
}

var (
	markdownParser = goldmark.New(goldmark.WithExtensions(extension.GFM))
	markdownPolicy = newMarkdownPolicy()
	codeClass      = regexp.MustCompile(`^language-[A-Za-z0-9_+.-]+$`)
)

// newMarkdownPolicy builds a whitelist for rendered Markdown: script tags,
// event handlers and javascript: URLs are removed by bluemonday while the
// structures the console renders (headings, lists, tables, code, quotes,
// links, images) survive.
func newMarkdownPolicy() *bluemonday.Policy {
	policy := bluemonday.UGCPolicy()
	policy.AllowElements("table", "thead", "tbody", "tfoot", "tr", "td", "th")
	policy.AllowAttrs("colspan", "rowspan").Matching(regexp.MustCompile(`^[0-9]{1,3}$`)).OnElements("td", "th")
	policy.AllowAttrs("class").Matching(codeClass).OnElements("code")
	return policy
}

func renderMarkdown(src []byte) []byte {
	var buf bytes.Buffer
	if err := markdownParser.Convert(src, &buf); err != nil {
		return []byte("<pre>" + stdhtml.EscapeString(string(src)) + "</pre>")
	}
	return markdownPolicy.SanitizeBytes(buf.Bytes())
}

// previewFile serves inline content for supported preview types. Text is
// truncated, everything else supports Range via http.ServeContent.
func (h *Handler) previewFile(w http.ResponseWriter, r *http.Request) {
	_, root, err := h.syncSetFileRoot(r.Context(), r.URL.Query().Get("sync_set_id"))
	if err != nil {
		writeError(w, err)
		return
	}
	rel, err := cleanRelPath(r.URL.Query().Get("path"))
	if err != nil {
		writeError(w, err)
		return
	}
	if rel == "" {
		writeError(w, apierr.BadRequest("缺少文件路径"))
		return
	}
	spec := previewSpecFor(rel)
	if spec.kind == previewNone {
		writeError(w, apierr.New(415, "unsupported_preview", "该文件类型不支持在线预览"))
		return
	}
	full, err := resolveUnder(root, rel)
	if err != nil {
		writeError(w, err)
		return
	}
	info, err := os.Lstat(full)
	if err != nil {
		writeError(w, fsError(err))
		return
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		writeError(w, apierr.BadRequest("只能预览普通文件"))
		return
	}
	f, err := os.Open(full)
	if err != nil {
		writeError(w, fsError(err))
		return
	}
	defer f.Close()

	name := path.Base(rel)
	header := w.Header()
	// The global console headers forbid framing; the PDF preview is embedded in
	// a same-origin iframe, so relax only that directive.
	header.Del("X-Frame-Options")
	header.Set("Content-Type", spec.mime)
	header.Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": name}))
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Cache-Control", "no-store")

	switch spec.kind {
	case previewText:
		data, err := io.ReadAll(io.LimitReader(f, textPreviewLimit+1))
		if err != nil {
			writeError(w, apierr.BadRequest("读取文件失败"))
			return
		}
		if len(data) > textPreviewLimit {
			data = data[:textPreviewLimit]
			header.Set("X-Preview-Truncated", "true")
		}
		header.Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	case previewMarkdown:
		data, err := io.ReadAll(io.LimitReader(f, textPreviewLimit+1))
		if err != nil {
			writeError(w, apierr.BadRequest("读取文件失败"))
			return
		}
		if len(data) > textPreviewLimit {
			data = data[:textPreviewLimit]
			header.Set("X-Preview-Truncated", "true")
		}
		rendered := renderMarkdown(data)
		// The sanitized fragment is inserted into the console page; the CSP also
		// keeps a directly opened preview document inert.
		header.Set("Content-Security-Policy",
			"sandbox; default-src 'none'; img-src 'self' data:")
		header.Set("Content-Length", strconv.Itoa(len(rendered)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(rendered)
	case previewImage:
		if strings.EqualFold(path.Ext(rel), ".svg") {
			// Scripts inside SVG must never run on the console origin, whether the
			// file is opened directly or embedded through <img>.
			header.Set("Content-Security-Policy",
				"sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:")
		}
		http.ServeContent(w, r, name, info.ModTime(), f)
	case previewPDF:
		header.Set("Content-Security-Policy", "frame-ancestors 'self'")
		http.ServeContent(w, r, name, info.ModTime(), f)
	default: // audio and video need Range support for seeking
		http.ServeContent(w, r, name, info.ModTime(), f)
	}
}

// thumbFile returns a small thumbnail for raster images and falls back to the
// original image for formats the standard library cannot decode.
func (h *Handler) thumbFile(w http.ResponseWriter, r *http.Request) {
	_, root, err := h.syncSetFileRoot(r.Context(), r.URL.Query().Get("sync_set_id"))
	if err != nil {
		writeError(w, err)
		return
	}
	rel, err := cleanRelPath(r.URL.Query().Get("path"))
	if err != nil {
		writeError(w, err)
		return
	}
	spec := previewSpecFor(rel)
	if spec.kind != previewImage {
		writeError(w, apierr.New(415, "unsupported_preview", "该文件类型没有缩略图"))
		return
	}
	full, err := resolveUnder(root, rel)
	if err != nil {
		writeError(w, err)
		return
	}
	info, err := os.Lstat(full)
	if err != nil {
		writeError(w, fsError(err))
		return
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		writeError(w, apierr.BadRequest("只能预览普通文件"))
		return
	}
	f, err := os.Open(full)
	if err != nil {
		writeError(w, fsError(err))
		return
	}
	defer f.Close()

	name := path.Base(rel)
	header := w.Header()
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": name}))
	header.Set("Cache-Control", "private, max-age=3600")

	switch strings.ToLower(path.Ext(rel)) {
	case ".jpg", ".jpeg", ".png", ".gif":
	default:
		// webp/bmp/svg: let the browser scale the original image.
		header.Set("Content-Type", spec.mime)
		http.ServeContent(w, r, name, info.ModTime(), f)
		return
	}

	img, _, err := image.Decode(f)
	if err != nil {
		if _, seekErr := f.Seek(0, io.SeekStart); seekErr != nil {
			writeError(w, apierr.BadRequest("读取图片失败"))
			return
		}
		header.Set("Content-Type", spec.mime)
		http.ServeContent(w, r, name, info.ModTime(), f)
		return
	}
	thumb := scaleDown(img, thumbMaxPixels)
	if strings.EqualFold(path.Ext(rel), ".jpg") || strings.EqualFold(path.Ext(rel), ".jpeg") {
		header.Set("Content-Type", "image/jpeg")
		_ = jpeg.Encode(w, thumb, &jpeg.Options{Quality: 85})
		return
	}
	header.Set("Content-Type", "image/png")
	_ = png.Encode(w, thumb)
}

// scaleDown box-filters src down to fit within max×max pixels.
func scaleDown(src image.Image, max int) image.Image {
	bounds := src.Bounds()
	sw, sh := bounds.Dx(), bounds.Dy()
	if sw <= 0 || sh <= 0 {
		return src
	}
	if sw <= max && sh <= max {
		return src
	}
	dw, dh := sw, sh
	if sw >= sh {
		dw = max
		dh = int(float64(sh)*float64(max)/float64(sw) + 0.5)
	} else {
		dh = max
		dw = int(float64(sw)*float64(max)/float64(sh) + 0.5)
	}
	if dw < 1 {
		dw = 1
	}
	if dh < 1 {
		dh = 1
	}
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		sy0 := bounds.Min.Y + y*sh/dh
		sy1 := bounds.Min.Y + (y+1)*sh/dh
		if sy1 <= sy0 {
			sy1 = sy0 + 1
		}
		for x := 0; x < dw; x++ {
			sx0 := bounds.Min.X + x*sw/dw
			sx1 := bounds.Min.X + (x+1)*sw/dw
			if sx1 <= sx0 {
				sx1 = sx0 + 1
			}
			var rr, gg, bb, aa, n uint64
			for sy := sy0; sy < sy1; sy++ {
				for sx := sx0; sx < sx1; sx++ {
					c := color.NRGBAModel.Convert(src.At(sx, sy)).(color.NRGBA)
					rr += uint64(c.R)
					gg += uint64(c.G)
					bb += uint64(c.B)
					aa += uint64(c.A)
					n++
				}
			}
			if n == 0 {
				n = 1
			}
			dst.SetNRGBA(x, y, color.NRGBA{
				R: uint8(rr / n),
				G: uint8(gg / n),
				B: uint8(bb / n),
				A: uint8(aa / n),
			})
		}
	}
	return dst
}
