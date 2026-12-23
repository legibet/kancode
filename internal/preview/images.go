package preview

import (
	"bytes"
	"container/list"
	"errors"
	"fmt"
	"image"
	_ "image/gif"  // DecodeBitmap decodes GIF
	_ "image/jpeg" // and JPEG
	_ "image/png"  // and PNG
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/egoist/mygo/ui"
	_ "golang.org/x/image/bmp"  // the image viewer shows BMP
	_ "golang.org/x/image/webp" // and WebP
)

// picture is a decoded image: a bitmap or an SVG, and what the viewers
// tell about it.
type picture struct {
	src ui.ImageSource
	// w and h are its natural size: pixels of the file for a bitmap (its
	// bitmap may hold fewer, scaled down), the size an SVG gives itself.
	w, h float32
	// format is "PNG", "JPEG", "SVG"…; size the bytes of the file.
	format string
	size   int64
	// missing lists what of an SVG MyGo doesn't draw.
	missing []string
	// cost is the memory it holds, for the cache's cap.
	cost int64
}

// maxPixels bounds the pixels of an image the previews decode: a small
// file can ask for gigabytes.
const maxPixels = 100 << 20

// decodePicture decodes data, an image of the file name, keeping no more
// than maxSide pixels along its longer side.
func decodePicture(name string, data []byte, maxSide int) (pic *picture, err error) {
	defer func() {
		// Decoders panic on some broken files.
		if r := recover(); r != nil {
			pic, err = nil, fmt.Errorf("decoding %s: %v", filepath.Base(name), r)
		}
	}()
	if isSVG(name, data) {
		svg, err := ui.ParseSVG(data)
		if err != nil {
			return nil, err
		}
		w, h := svg.Size()
		return &picture{src: svg, w: w, h: h, format: "SVG", size: int64(len(data)), missing: svg.Unsupported(),
			cost: int64(len(data)) * 4}, nil
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxPixels {
		return nil, fmt.Errorf("%d × %d pixels is too large to show", cfg.Width, cfg.Height)
	}
	b, err := ui.DecodeBitmapScaled(data, maxSide)
	if err != nil {
		return nil, err
	}
	bw, bh := b.Size()
	w, h := float32(cfg.Width), float32(cfg.Height)
	if (bw > bh) != (cfg.Width > cfg.Height) && bw != bh {
		// Turned upright by its EXIF orientation.
		w, h = h, w
	}
	return &picture{src: b, w: w, h: h, format: strings.ToUpper(format), size: int64(len(data)), cost: int64(bw) * int64(bh) * 4}, nil
}

// isSVG reports whether data, of the file name, is an SVG.
func isSVG(name string, data []byte) bool {
	if strings.EqualFold(filepath.Ext(name), ".svg") {
		return true
	}
	head := data[:min(len(data), 1024)]
	return bytes.Contains(head, []byte("<svg")) && !bytes.HasPrefix(head, []byte("\x89PNG"))
}

// pictureCache keeps decoded images for the whole process, the most
// recently used first, up to limit bytes: the previews of every window
// share it, and a picture shown again doesn't decode again.
type pictureCache struct {
	mu      sync.Mutex
	limit   int64
	held    int64
	order   *list.List // of *cachedPicture, the most recent first
	entries map[string]*list.Element
	// loading are the loads running, which others asking for the same
	// key wait for rather than decode again.
	loading map[string]*pictureLoad
}

type cachedPicture struct {
	key string
	pic *picture
}

type pictureLoad struct {
	done chan struct{}
	pic  *picture
	err  error
}

// pictures is the cache of the image viewers' and the Markdown previews'
// images. 256 MB holds a few large photos or many small pictures.
var pictures = newPictureCache(256 << 20)

func newPictureCache(limit int64) *pictureCache {
	return &pictureCache{limit: limit, order: list.New(), entries: map[string]*list.Element{}, loading: map[string]*pictureLoad{}}
}

// get returns the picture kept under key.
func (c *pictureCache) get(key string) (*picture, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[key]; ok {
		c.order.MoveToFront(e)
		return e.Value.(*cachedPicture).pic, true
	}
	return nil, false
}

// put keeps pic under key, letting go of the pictures used longest ago
// beyond the limit; the one just put stays even when it alone is larger.
func (c *pictureCache) put(key string, pic *picture) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[key]; ok {
		c.held -= e.Value.(*cachedPicture).pic.cost
		c.order.Remove(e)
	}
	c.entries[key] = c.order.PushFront(&cachedPicture{key, pic})
	c.held += pic.cost
	for c.held > c.limit && c.order.Len() > 1 {
		last := c.order.Back()
		cp := last.Value.(*cachedPicture)
		c.order.Remove(last)
		delete(c.entries, cp.key)
		c.held -= cp.pic.cost
	}
}

// load returns the picture under key, decoding what read returns when
// the cache has none. Call it off the main thread: it reads and decodes.
func (c *pictureCache) load(key, name string, maxSide int, read func() ([]byte, error)) (*picture, error) {
	if pic, ok := c.get(key); ok {
		return pic, nil
	}
	c.mu.Lock()
	if l, ok := c.loading[key]; ok {
		c.mu.Unlock()
		<-l.done
		return l.pic, l.err
	}
	l := &pictureLoad{done: make(chan struct{})}
	c.loading[key] = l
	c.mu.Unlock()

	data, err := read()
	if err == nil {
		l.pic, err = decodePicture(name, data, maxSide)
	}
	l.err = err
	if err == nil {
		c.put(key, l.pic)
	}
	c.mu.Lock()
	delete(c.loading, key)
	c.mu.Unlock()
	close(l.done)
	return l.pic, l.err
}

// fileKey names the file at path as it is now, so that a changed file is
// decoded anew: its path, size and modification time.
func fileKey(path string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}
	return fmt.Sprintf("%s\x00%d\x00%d", path, fi.Size(), fi.ModTime().UnixNano()), nil
}

// maxFileSize bounds the image files the previews read.
const maxFileSize = 64 << 20

// readImageFile reads an image file, refusing one larger than the
// previews show.
func readImageFile(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if fi.Size() > maxFileSize {
		return nil, fmt.Errorf("%s is too large to show (%d MB)", filepath.Base(path), fi.Size()>>20)
	}
	return os.ReadFile(path)
}
