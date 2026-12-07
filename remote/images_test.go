package remote

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeJPEG 是带 JPEG 文件头的任意数据，够让内容嗅探认成图片。
func fakeJPEG(n int) []byte {
	b := bytes.Repeat([]byte{0x42}, n)
	copy(b, []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00})
	return b
}

func putAll(t *testing.T, s *ImageStore, upload string, data []byte, chunk int) string {
	t.Helper()
	var id string
	for off := 0; off < len(data); off += chunk {
		end := min(off+chunk, len(data))
		got, err := s.Put(upload, off, len(data), data[off:end])
		if err != nil {
			t.Fatalf("Put(offset=%d): %v", off, err)
		}
		if end < len(data) && got != "" {
			t.Fatalf("还没收齐就返回了图片 id %q", got)
		}
		id = got
	}
	return id
}

func TestImageStoreAssemblesChunksIntoPrivateFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hivetty-paste")
	s := NewImageStore(dir)
	data := fakeJPEG(100_000)
	id := putAll(t, s, "up-00000001", data, 44<<10)
	if !regexp.MustCompile(`^phone-\d{8}-\d{6}-[0-9a-f]{8}\.jpg$`).MatchString(id) {
		t.Fatalf("图片 id 格式不对: %q", id)
	}
	path, err := s.Path(id)
	if err != nil {
		t.Fatalf("Path: %v", err)
	}
	if filepath.Dir(path) != dir {
		t.Fatalf("图片应存在 %s 下，实际 %s", dir, path)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("落盘内容与上传的不一致: err=%v len=%d", err, len(got))
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("图片文件权限应为 0600，实际 %v", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Fatalf("图片目录权限应为 0700，实际 %v", fi.Mode().Perm())
	}
}

func TestImageStoreRejectsBrokenUploads(t *testing.T) {
	s := NewImageStore(t.TempDir())
	data := fakeJPEG(1000)
	cases := []struct {
		name   string
		upload string
		offset int
		total  int
		data   []byte
		want   error
	}{
		{"上传编号不合法", "../x", 0, 1000, data[:10], ErrBadParams},
		{"大小为 0", "up-00000002", 0, 0, data[:10], ErrBadParams},
		{"超过上限", "up-00000003", 0, maxImageBytes + 1, data[:10], ErrTooLarge},
		{"空数据块", "up-00000004", 0, 1000, nil, ErrBadParams},
		{"没有开头就续传", "up-00000005", 500, 1000, data[:10], ErrBadParams},
		{"超出声明的大小", "up-00000006", 0, 5, data[:10], ErrBadParams},
	}
	for _, c := range cases {
		if _, err := s.Put(c.upload, c.offset, c.total, c.data); !errors.Is(err, c.want) {
			t.Errorf("%s: 应返回 %v，实际 %v", c.name, c.want, err)
		}
	}

	// 中间丢了一块：后面的块对不上偏移，必须拒绝，不能拼出一张错位的图。
	if _, err := s.Put("up-00000007", 0, 1000, data[:100]); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put("up-00000007", 200, 1000, data[200:300]); !errors.Is(err, ErrBadParams) {
		t.Fatalf("偏移对不上应拒绝，实际 %v", err)
	}
	// 从 0 重新开始可以（手机断线重连后重传）。
	if id := putAll(t, s, "up-00000007", data, 300); id == "" {
		t.Fatal("从头重传应成功")
	}
}

func TestImageStoreOnlyKeepsImages(t *testing.T) {
	dir := t.TempDir()
	s := NewImageStore(dir)
	text := []byte(strings.Repeat("#!/bin/sh\necho hi\n", 10))
	if _, err := s.Put("up-00000010", 0, len(text), text); !errors.Is(err, ErrBadParams) {
		t.Fatalf("不是图片应拒绝，实际 %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("被拒绝的内容不应落盘: %v", entries)
	}
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 64)...)
	id, err := s.Put("up-00000011", 0, len(png), png)
	if err != nil || !strings.HasSuffix(id, ".png") {
		t.Fatalf("PNG 应按 .png 保存: id=%q err=%v", id, err)
	}
}

// 手机只能引用 daemon 自己存下的图片，不能借图片 id 让 agent 读任意文件。
func TestImageStorePathOnlyAcceptsItsOwnImages(t *testing.T) {
	dir := t.TempDir()
	s := NewImageStore(dir)
	_ = os.WriteFile(filepath.Join(dir, "paste-20261204-120000-abcd.png"), []byte("x"), 0o600)
	for _, id := range []string{
		"", "../../etc/passwd", "/etc/passwd", "phone-20261204-120000-0123abcd.jpg/../x",
		"paste-20261204-120000-abcd.png",     // Mac 上粘贴的截图：不是手机传的
		"phone-20261204-120000-0123abcd.jpg", // 格式对，但文件不存在（已过期）
	} {
		if _, err := s.Path(id); !errors.Is(err, ErrBadParams) {
			t.Errorf("Path(%q) 应拒绝，实际 %v", id, err)
		}
	}
}

func TestImageStoreLimitsPendingUploadsAndForgetsIdleOnes(t *testing.T) {
	s := NewImageStore(t.TempDir())
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local)
	s.now = func() time.Time { return now }
	part := fakeJPEG(10)
	for i := 0; i < maxPendingUploads; i++ {
		if _, err := s.Put("up-pending-"+string(rune('a'+i)), 0, 1000, part); err != nil {
			t.Fatalf("第 %d 个未完成的上传应被接受: %v", i+1, err)
		}
	}
	if _, err := s.Put("up-pending-z", 0, 1000, part); !errors.Is(err, ErrBadParams) {
		t.Fatalf("未完成的上传太多时应拒绝，实际 %v", err)
	}
	now = now.Add(uploadIdleTimeout + time.Second)
	if _, err := s.Put("up-pending-z", 0, 1000, part); err != nil {
		t.Fatalf("闲置太久的上传应被丢弃、腾出位置: %v", err)
	}
	if _, err := s.Put("up-pending-a", 10, 1000, part); !errors.Is(err, ErrBadParams) {
		t.Fatalf("被丢弃的上传不能再续传，实际 %v", err)
	}
}

func TestImageStorePrunesImagesAfterADay(t *testing.T) {
	dir := t.TempDir()
	s := NewImageStore(dir)
	old := filepath.Join(dir, "phone-20261201-120000-0123abcd.jpg")
	fresh := filepath.Join(dir, "phone-20261204-110000-0123abcd.jpg")
	macPaste := filepath.Join(dir, "paste-20261201-120000-abcd.png")
	for _, p := range []string{old, fresh, macPaste} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stale := time.Now().Add(-imageMaxAge - time.Hour)
	_ = os.Chtimes(old, stale, stale)
	_ = os.Chtimes(macPaste, stale, stale)

	putAll(t, s, "up-00000020", fakeJPEG(100), 100)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("超过一天的手机图片应被清理")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("一天以内的手机图片应保留")
	}
	if _, err := os.Stat(macPaste); err != nil {
		t.Fatal("Mac 上粘贴的截图由桌面端自己清理，这里不应删除")
	}
}

func uploadImage(t *testing.T, h *Handlers, upload string, data []byte) string {
	t.Helper()
	var id string
	for off := 0; off < len(data); off += imageChunkForTest {
		end := min(off+imageChunkForTest, len(data))
		params, _ := json.Marshal(map[string]any{"upload": upload, "offset": off, "total": len(data), "data": base64.StdEncoding.EncodeToString(data[off:end])})
		res, perr := call(t, h, "image.upload", string(params))
		if perr != nil {
			t.Fatalf("image.upload offset=%d: %v", off, perr)
		}
		r := res.(ImageUploadResult)
		if r.Received != end {
			t.Fatalf("已收到的字节数应为 %d，实际 %d", end, r.Received)
		}
		id = r.ID
	}
	if id == "" {
		t.Fatal("收齐后应返回图片 id")
	}
	return id
}

// 和手机页面（web/images.js）一样按 44 KiB 一块上传。
const imageChunkForTest = 44 << 10

func TestHandlersAttachUploadedImagesToMessagesAndTasks(t *testing.T) {
	dir := t.TempDir()
	fb := newFakeBackend()
	h := &Handlers{Backend: fb, Images: NewImageStore(dir)}
	a := uploadImage(t, h, "up-a0000001", fakeJPEG(100_000))
	b := uploadImage(t, h, "up-b0000001", fakeJPEG(10))
	pa, pb := filepath.Join(dir, a), filepath.Join(dir, b)

	cases := []struct{ method, params, want string }{
		{"workspace.send", `{"wid":"ws-1","text":"看看这个报错","images":["` + a + `","` + b + `"]}`, "SendText ws-1 看看这个报错 images=" + pa + "," + pb},
		// 只发图片、不写文字也可以。
		{"workspace.send", `{"wid":"ws-1","text":"","images":["` + a + `"]}`, "SendText ws-1  images=" + pa},
		{"workspace.create", `{"repo_id":"r1","agent":"claude","worktree":true,"prompt":"照着设计稿做","images":["` + b + `"]}`, "Create r1 claude true 照着设计稿做 images=" + pb},
	}
	for _, tc := range cases {
		if _, perr := call(t, h, tc.method, tc.params); perr != nil {
			t.Fatalf("%s %s 不应报错: %v", tc.method, tc.params, perr)
		}
		if got := fb.lastCall(); got != tc.want {
			t.Fatalf("%s 应调用 %q，实际 %q", tc.method, tc.want, got)
		}
	}
}

func TestHandlersRejectBadImagesWithoutCallingBackend(t *testing.T) {
	dir := t.TempDir()
	store := NewImageStore(dir)
	id := uploadImage(t, &Handlers{Backend: newFakeBackend(), Images: store}, "up-c0000001", fakeJPEG(10))
	five := `["` + strings.Join([]string{id, id, id, id, id}, `","`) + `"]`
	cases := []struct {
		name, method, params, code string
		noImages                   bool
	}{
		{"伪造的图片 id", "workspace.send", `{"wid":"ws-1","text":"x","images":["../../etc/passwd"]}`, CodeBadParams, false},
		{"图片超过 4 张", "workspace.send", `{"wid":"ws-1","text":"x","images":` + five + `}`, CodeBadParams, false},
		{"新任务图片超过 4 张", "workspace.create", `{"repo_id":"r1","agent":"claude","prompt":"x","images":` + five + `}`, CodeBadParams, false},
		{"新任务只有图片没有描述", "workspace.create", `{"repo_id":"r1","agent":"claude","prompt":" ","images":["` + id + `"]}`, CodeBadParams, false},
		{"既没文字也没图片", "workspace.send", `{"wid":"ws-1","text":" ","images":[]}`, CodeBadParams, false},
		{"数据不是 base64", "image.upload", `{"upload":"up-d0000001","offset":0,"total":10,"data":"%%%"}`, CodeBadParams, false},
		{"图片过大", "image.upload", `{"upload":"up-d0000002","offset":0,"total":99999999,"data":"QUJD"}`, CodeTooLarge, false},
		{"没开图片功能时上传", "image.upload", `{"upload":"up-d0000003","offset":0,"total":3,"data":"QUJD"}`, CodeUnknownMethod, true},
		{"没开图片功能时附图", "workspace.send", `{"wid":"ws-1","text":"x","images":["` + id + `"]}`, CodeBadParams, true},
	}
	for _, tc := range cases {
		fb := newFakeBackend()
		h := &Handlers{Backend: fb, Images: store}
		if tc.noImages {
			h.Images = nil
		}
		_, perr := call(t, h, tc.method, tc.params)
		if perr == nil || perr.Code != tc.code {
			t.Fatalf("%s：应返回 %s，实际 %v", tc.name, tc.code, perr)
		}
		if fb.callCount() != 0 {
			t.Fatalf("%s：不应调用后端，实际调用 %q", tc.name, fb.lastCall())
		}
	}
}

// 手机按 44 KiB 一块上传：编码成 base64、包成 image.upload 的参数后仍在协议的 64 KB 上限以内，
// 不用放宽协议和中继的任何限制。
func TestImageChunkFitsInOneMessage(t *testing.T) {
	params, _ := json.Marshal(map[string]any{"upload": strings.Repeat("u", 64), "offset": maxImageBytes, "total": maxImageBytes,
		"data": base64.StdEncoding.EncodeToString(make([]byte, imageChunkForTest))})
	if len(params) > maxParamsBytes {
		t.Fatalf("一块的参数有 %d 字节，超过协议上限 %d", len(params), maxParamsBytes)
	}
}

func TestHandlersAdvertiseImagesOnlyWhenEnabled(t *testing.T) {
	if got := (&Handlers{Backend: newFakeBackend(), Images: NewImageStore(t.TempDir())}).Features(); !slices.Contains(got, FeatureImages) {
		t.Fatalf("开了图片功能应声明 %q: %v", FeatureImages, got)
	}
	if got := (&Handlers{Backend: newFakeBackend()}).Features(); slices.Contains(got, FeatureImages) {
		t.Fatalf("没开图片功能时不应声明 %q: %v", FeatureImages, got)
	}
}
