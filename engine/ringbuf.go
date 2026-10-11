package engine

import "sync"

// ringBuf 是一个线程安全的固定容量环形字节缓冲：写满后覆盖最旧内容，
// 保留最近的输出（agent 日志可能无限增长，只留尾部即可）。
type ringBuf struct {
	mu   sync.Mutex
	buf  []byte
	max  int
	pos  int // 下一个写入位置
	full bool
}

func newRingBuf(max int) *ringBuf {
	if max <= 0 {
		max = 64 << 10
	}
	return &ringBuf{buf: make([]byte, max), max: max}
}

func (r *ringBuf) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(p)
	for _, b := range p {
		r.buf[r.pos] = b
		r.pos++
		if r.pos == r.max {
			r.pos = 0
			r.full = true
		}
	}
	return n, nil
}

// Bytes 返回按时间顺序排列的全部内容（处理了环形回绕）。
func (r *ringBuf) Bytes() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.full {
		return r.buf[:r.pos]
	}
	out := make([]byte, 0, r.max)
	out = append(out, r.buf[r.pos:]...)
	out = append(out, r.buf[:r.pos]...)
	return out
}
