package remote

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// pipeConn 把子进程的标准输入输出当作一条按包收发的通道。
type pipeConn struct {
	in    io.Writer
	lines chan string
}

var errUnsupportedRuntime = errors.New("这个 Node 版本不支持 X25519")

func (p *pipeConn) ReadPacket(ctx context.Context) ([]byte, error) {
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case line, ok := <-p.lines:
			if !ok {
				return nil, io.EOF
			}
			tag, rest, _ := strings.Cut(line, " ")
			switch tag {
			case "P":
				return hex.DecodeString(rest)
			case "U":
				return nil, errUnsupportedRuntime
			case "E":
				return nil, fmt.Errorf("网页端报错: %s", rest)
			}
		}
	}
}

func (p *pipeConn) WritePacket(_ context.Context, packet []byte) error {
	_, err := io.WriteString(p.in, hex.EncodeToString(packet)+"\n")
	return err
}

func (p *pipeConn) Close(string) error { return nil }

// 网页端的 Noise 握手和分块是手写的（浏览器里没有现成的库可用），
// 这里让它和 daemon 端真正握一次手、互发大消息，保证两边对得上。
func TestRelayWebClientInteroperatesWithDaemon(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("没有安装 node，跳过网页端互通测试")
	}
	static, err := noiseSuite.GenerateKeypair(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	room := relayRoom("interop")
	relayJS, _ := filepath.Abs("web/relay.js")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "testdata/relay_interop.js", relayJS, base64.RawURLEncoding.EncodeToString(static.Public), room)
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close(); _ = cmd.Wait() }()

	conn := &pipeConn{in: stdin, lines: make(chan string, 64)}
	go func() {
		defer close(conn.lines)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
		for sc.Scan() {
			conn.lines <- sc.Text()
		}
	}()

	sc, err := acceptSecure(ctx, conn, static, securePrologue(room), 1<<20)
	if errors.Is(err, errUnsupportedRuntime) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatalf("握手失败: %v\n%s", err, stderr.String())
	}
	var hello struct {
		Hello string `json:"hello"`
		N     int    `json:"n"`
	}
	if err := sc.ReadJSON(ctx, &hello); err != nil || hello.Hello != "你好" || hello.N != 1 {
		t.Fatalf("应收到网页端的第一条消息，实际 %+v err=%v\n%s", hello, err, stderr.String())
	}

	big := strings.Repeat("改动+", 60000) + "结尾" // 约 420 KB，要拆成多个密文包
	if err := sc.WriteJSON(ctx, map[string]string{"big": big}); err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Got  int    `json:"got"`
		Tail string `json:"tail"`
		Echo string `json:"echo"`
	}
	if err := sc.ReadJSON(ctx, &reply); err != nil {
		t.Fatalf("应收到网页端的回复: %v\n%s", err, stderr.String())
	}
	// JS 的 length 按 UTF-16 码元计，这里全是基本平面的字符，和 Go 的字符数一致。
	if want := len([]rune(big)); reply.Got != want || reply.Tail != "动+结尾" {
		t.Fatalf("网页端应完整收到大消息：长度 %d（应为 %d），结尾 %q", reply.Got, want, reply.Tail)
	}
	if reply.Echo != strings.Repeat("回", 50000) {
		t.Fatalf("网页端发来的大消息应完整送达，实际长度 %d", len(reply.Echo))
	}
}
