package remote

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// maxImageBytes 是一张图片的上限。手机会先把图片缩到长边 2048、转成 JPEG，通常只有几百 KB。
	maxImageBytes = 8 << 20
	// maxImagesPerMessage 是一条消息（或一个新任务）最多附带的图片数。
	maxImagesPerMessage = 4
	// maxPendingUploads 是同时进行中的上传数，防止半截的上传占住内存。
	maxPendingUploads = 4
	uploadIdleTimeout = 5 * time.Minute
	// imageMaxAge 之后图片文件被清理，与 Mac 上粘贴截图的临时文件一致（见 paste_image.go）。
	imageMaxAge = 24 * time.Hour
)

var (
	uploadIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
	imageIDRE  = regexp.MustCompile(`^phone-\d{8}-\d{6}-[0-9a-f]{8}\.(?:jpg|png|gif|webp)$`)
	imageExts  = map[string]string{"image/jpeg": "jpg", "image/png": "png", "image/gif": "gif", "image/webp": "webp"}
)

// DefaultImageDir 是手机图片的存放目录：与 Mac 上粘贴截图共用 $TMPDIR/hivetty-paste，
// 手机的文件以 phone- 开头，桌面端只清理自己的 paste-*.png，两边互不干扰。
func DefaultImageDir() string {
	return filepath.Join(os.TempDir(), "hivetty-paste")
}

type pendingUpload struct {
	buf     []byte
	total   int
	touched time.Time
}

// ImageStore 收下手机分块上传的图片，存成临时文件，交给 agent 时用文件路径。
// 手机拿到的是文件名（图片 id），发消息时再换回路径：只认这里存下的文件，手机指定不了任意路径。
type ImageStore struct {
	dir string
	now func() time.Time

	mu      sync.Mutex
	uploads map[string]*pendingUpload
}

func NewImageStore(dir string) *ImageStore {
	return &ImageStore{dir: dir, now: time.Now, uploads: map[string]*pendingUpload{}}
}

// Put 收下一块数据。offset 必须等于这个上传已收到的字节数；offset 为 0 时从头开始（重传）。
// 收齐 total 字节后检查内容确实是图片并落盘，返回图片 id；没收齐时返回空串。
func (s *ImageStore) Put(upload string, offset, total int, data []byte) (string, error) {
	switch {
	case !uploadIDRE.MatchString(upload):
		return "", fmt.Errorf("%w: 上传编号不合法", ErrBadParams)
	case total <= 0:
		return "", fmt.Errorf("%w: 图片大小不合法", ErrBadParams)
	case total > maxImageBytes:
		return "", fmt.Errorf("%w: 图片超过 %d MB", ErrTooLarge, maxImageBytes>>20)
	case len(data) == 0:
		return "", fmt.Errorf("%w: 图片数据为空", ErrBadParams)
	}

	s.mu.Lock()
	now := s.now()
	for k, u := range s.uploads {
		if now.Sub(u.touched) > uploadIdleTimeout {
			delete(s.uploads, k)
		}
	}
	u := s.uploads[upload]
	if offset == 0 {
		if u == nil && len(s.uploads) >= maxPendingUploads {
			s.mu.Unlock()
			return "", fmt.Errorf("%w: 同时上传的图片太多，请稍后再试", ErrBadParams)
		}
		u = &pendingUpload{total: total}
		s.uploads[upload] = u
	}
	if u == nil || u.total != total || len(u.buf) != offset {
		delete(s.uploads, upload)
		s.mu.Unlock()
		return "", fmt.Errorf("%w: 上传中断了，请重新添加图片", ErrBadParams)
	}
	if offset+len(data) > total {
		delete(s.uploads, upload)
		s.mu.Unlock()
		return "", fmt.Errorf("%w: 图片数据超出声明的大小", ErrBadParams)
	}
	u.buf = append(u.buf, data...)
	u.touched = now
	if len(u.buf) < total {
		s.mu.Unlock()
		return "", nil
	}
	delete(s.uploads, upload)
	s.mu.Unlock()
	return s.save(u.buf, now)
}

func (s *ImageStore) save(data []byte, now time.Time) (string, error) {
	ext, ok := imageExts[http.DetectContentType(data)]
	if !ok {
		return "", fmt.Errorf("%w: 只支持 JPEG、PNG、GIF、WebP 图片", ErrBadParams)
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return "", fmt.Errorf("保存图片失败: %w", err)
	}
	s.prune(now)
	var rb [4]byte
	_, _ = rand.Read(rb[:])
	id := fmt.Sprintf("phone-%s-%s.%s", now.Format("20060102-150405"), hex.EncodeToString(rb[:]), ext)
	f, err := os.OpenFile(filepath.Join(s.dir, id), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("保存图片失败: %w", err)
	}
	_, werr := f.Write(data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(f.Name())
		return "", fmt.Errorf("保存图片失败: %w", werr)
	}
	return id, nil
}

// prune 删掉超过 imageMaxAge 的手机图片。
func (s *ImageStore) prune(now time.Time) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !imageIDRE.MatchString(e.Name()) {
			continue
		}
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > imageMaxAge {
			_ = os.Remove(filepath.Join(s.dir, e.Name()))
		}
	}
}

// Path 把图片 id 换成文件路径。只接受这里存下、还没被清理的文件。
func (s *ImageStore) Path(id string) (string, error) {
	if !imageIDRE.MatchString(id) {
		return "", fmt.Errorf("%w: 图片编号不合法", ErrBadParams)
	}
	p := filepath.Join(s.dir, id)
	if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%w: 图片已过期，请重新添加", ErrBadParams)
	}
	return p, nil
}

// paths 把一组图片 id 换成路径，任何一个无效都整体失败。
func (s *ImageStore) paths(ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if s == nil {
		return nil, fmt.Errorf("%w: 不支持图片", ErrBadParams)
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		p, err := s.Path(strings.TrimSpace(id))
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}
