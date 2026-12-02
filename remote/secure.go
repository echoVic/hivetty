package remote

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"

	"github.com/flynn/noise"
)

// 经中继时，手机与 daemon 之间用 Noise NK 建立端到端加密：手机在配对时拿到 daemon 的
// 静态公钥，握手后双方各有一把会话密钥，中继只看得到密文。握手只证明「对面是 daemon」；
// 手机是谁，仍由隧道里的 hello（设备 token）来认。
//
// 一条协议消息可能超过 Noise 单条 65535 字节的上限（比如 Diff），所以明文按块切开：
// 每个密文包解开后的第一个字节是标志，0 表示这条消息到此结束，1 表示后面还有。
const (
	secureProtocol  = "hivetty-relay-v1"
	secureChunkSize = 60000
	// securePacketMax 是一个密文包的最大长度：一块明文 + 标志字节 + AEAD 标签。
	securePacketMax = secureChunkSize + 1 + 16

	chunkFinal byte = 0
	chunkMore  byte = 1
)

var (
	noiseSuite      = noise.NewCipherSuite(noise.DH25519, noise.CipherAESGCM, noise.HashSHA256)
	errSecureFrame  = errors.New("remote: 加密帧格式不对")
	errSecureTooBig = errors.New("remote: 消息超过长度上限")
)

// packetConn 按包收发密文，由中继上的一条虚连接实现。
type packetConn interface {
	ReadPacket(ctx context.Context) ([]byte, error)
	WritePacket(ctx context.Context, p []byte) error
	Close(reason string) error
}

// securePrologue 把握手绑定到协议版本和房间号，换个房间重放握手包不会成功。
func securePrologue(room string) []byte { return []byte(secureProtocol + ":" + room) }

// staticKey 返回 daemon 的 X25519 密钥对，供 Noise 握手使用。
func (s *Store) staticKey() (noise.DHKey, error) {
	s.mu.Lock()
	raw := s.cfg.PrivateKey
	s.mu.Unlock()
	if raw == "" {
		return noise.DHKey{}, errors.New("尚未生成 daemon 密钥")
	}
	b, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return noise.DHKey{}, err
	}
	key, err := ecdh.X25519().NewPrivateKey(b)
	if err != nil {
		return noise.DHKey{}, err
	}
	return noise.DHKey{Private: key.Bytes(), Public: key.PublicKey().Bytes()}, nil
}

// secureConn 是握手完成后的加密通道，实现协议层的 Conn。
// 读取只能由一个 goroutine 进行（Serve 就是这样用的）；写入可以并发。
type secureConn struct {
	pc        packetConn
	recv      *noise.CipherState
	readLimit int

	wmu  sync.Mutex
	send *noise.CipherState
}

// acceptSecure 以应答方身份完成 Noise NK 握手。握手包解不开（对方拿的公钥不对、
// 或根本不是我们的客户端）就返回错误，调用方直接断开，不回任何内容。
func acceptSecure(ctx context.Context, pc packetConn, static noise.DHKey, prologue []byte, readLimit int) (*secureConn, error) {
	hs, err := noise.NewHandshakeState(noise.Config{
		CipherSuite:   noiseSuite,
		Random:        rand.Reader,
		Pattern:       noise.HandshakeNK,
		Initiator:     false,
		Prologue:      prologue,
		StaticKeypair: static,
	})
	if err != nil {
		return nil, err
	}
	first, err := pc.ReadPacket(ctx)
	if err != nil {
		return nil, err
	}
	if _, _, _, err := hs.ReadMessage(nil, first); err != nil {
		return nil, err
	}
	reply, fromPhone, toPhone, err := hs.WriteMessage(nil, nil)
	if err != nil {
		return nil, err
	}
	if fromPhone == nil || toPhone == nil {
		return nil, errors.New("remote: 握手没有产生会话密钥")
	}
	if err := pc.WritePacket(ctx, reply); err != nil {
		return nil, err
	}
	return &secureConn{pc: pc, recv: fromPhone, send: toPhone, readLimit: readLimit}, nil
}

func (s *secureConn) ReadJSON(ctx context.Context, v any) error {
	var msg []byte
	for {
		packet, err := s.pc.ReadPacket(ctx)
		if err != nil {
			return err
		}
		if len(packet) > securePacketMax {
			return errSecureTooBig
		}
		plain, err := s.recv.Decrypt(nil, nil, packet)
		if err != nil {
			return err
		}
		if len(plain) == 0 || plain[0] > chunkMore {
			return errSecureFrame
		}
		msg = append(msg, plain[1:]...)
		if len(msg) > s.readLimit {
			return errSecureTooBig
		}
		if plain[0] == chunkFinal {
			break
		}
	}
	return json.Unmarshal(msg, v)
}

func (s *secureConn) WriteJSON(ctx context.Context, v any) error {
	msg, err := json.Marshal(v)
	if err != nil {
		return err
	}
	// 整条消息的各块必须连续发出，nonce 也必须按发送顺序递增，所以整个过程持锁。
	s.wmu.Lock()
	defer s.wmu.Unlock()
	for {
		n, flag := len(msg), chunkFinal
		if n > secureChunkSize {
			n, flag = secureChunkSize, chunkMore
		}
		plain := make([]byte, 0, n+1)
		plain = append(plain, flag)
		plain = append(plain, msg[:n]...)
		packet, err := s.send.Encrypt(nil, nil, plain)
		if err != nil {
			return err
		}
		if err := s.pc.WritePacket(ctx, packet); err != nil {
			return err
		}
		msg = msg[n:]
		if flag == chunkFinal {
			return nil
		}
	}
}

func (s *secureConn) Close(reason string) error { return s.pc.Close(reason) }
