// Package wsproxy 极简 WebSocket 实现（RFC6455 子集），
// 专用于把浏览器与 PVE 的 VNC WebSocket 逐帧对拷，不引入第三方依赖。
// 支持：握手应答、握手发起、二进制/文本帧透传、ping/pong、close。不支持分片与扩展。
package wsproxy

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

var errClosed = errors.New("ws connection closed")

// AcceptKey 计算 Sec-WebSocket-Accept。
func AcceptKey(key string) string {
	h := sha1.New()
	h.Write([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// Conn 一条 WebSocket 连接（服务端或客户端视角）。
type Conn struct {
	conn     net.Conn
	br       *bufio.Reader
	asClient bool          // 作为 WS 客户端时，写出帧必须带掩码
	wmu      chan struct{} // 写锁（用带缓冲 channel 当互斥锁，避免引入 sync 的同时也简单可靠）
}

func NewConn(c net.Conn, br *bufio.Reader, asClient bool) *Conn {
	w := make(chan struct{}, 1)
	w <- struct{}{}
	return &Conn{conn: c, br: br, asClient: asClient, wmu: w}
}

func (c *Conn) lock() { <-c.wmu }
func (c *Conn) unlock() { c.wmu <- struct{}{} }

func (c *Conn) RemoteAddr() net.Addr { return c.conn.RemoteAddr() }
func (c *Conn) Close() error         { return c.conn.Close() }

// ReadFrame 读取一帧，返回 opcode 与 payload；控制帧（ping/close）内部处理：
// 收到 ping 自动回 pong，收到 close 返回 errClosed。
// 数据帧 opcode 归一化为 2（binary）。
// 注意：控制帧用循环消化，不用递归——对端连发 ping 时递归会一路涨栈。
func (c *Conn) ReadFrame() (byte, []byte, error) {
	for {
		opcode, payload, fin, err := c.readFrameOnce()
		if err != nil {
			return 0, nil, err
		}
		switch opcode {
		case 0x9: // ping -> pong
			if err := c.writeControl(0xA, payload); err != nil {
				return 0, nil, err
			}
			continue
		case 0xA: // pong 忽略
			continue
		case 0x8: // close
			_ = c.writeControl(0x8, payload)
			return 0, nil, errClosed
		}
		if !fin {
			// 简化处理：不分片重组（noVNC/VNC 流量为整帧），遇到分片继续读后续帧拼接
			for {
				op, more, moreFin, err := c.readFrameOnce()
				if err != nil {
					return 0, nil, err
				}
				payload = append(payload, more...)
				if moreFin || op != 0 {
					break
				}
				if len(payload) > maxFrameSize {
					return 0, nil, fmt.Errorf("frame too large after reassembly")
				}
			}
		}
		if opcode == 1 { // 文本帧按二进制透传
			opcode = 2
		}
		return opcode, payload, nil
	}
}

// maxFrameSize VNC 单帧不会超过 32MB，作为防御性上限（分片拼接后的总长同样适用）。
const maxFrameSize = 32 << 20

// readFrameOnce 读一个原始帧（不处理 ping/pong/close），返回 opcode、payload、FIN。
func (c *Conn) readFrameOnce() (byte, []byte, bool, error) {
	var h1, h2 byte
	var err error
	if h1, err = c.br.ReadByte(); err != nil {
		return 0, nil, false, err
	}
	if h2, err = c.br.ReadByte(); err != nil {
		return 0, nil, false, err
	}
	fin := h1&0x80 != 0
	opcode := h1 & 0x0f
	masked := h2&0x80 != 0
	length := uint64(h2 & 0x7f)

	switch length {
	case 126:
		var b [2]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return 0, nil, false, err
		}
		length = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return 0, nil, false, err
		}
		length = binary.BigEndian.Uint64(b[:])
	}
	if length > maxFrameSize {
		return 0, nil, false, fmt.Errorf("frame too large: %d", length)
	}
	var mask [4]byte
	if masked {
		if _, err = io.ReadFull(c.br, mask[:]); err != nil {
			return 0, nil, false, err
		}
	}
	payload := make([]byte, length)
	if _, err = io.ReadFull(c.br, payload); err != nil {
		return 0, nil, false, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return opcode, payload, fin, nil
}

// WriteData 写一帧数据（binary），由 asClient 决定是否加掩码。
func (c *Conn) WriteData(payload []byte) error {
	c.lock()
	defer c.unlock()
	return c.writeFrame(0x2, payload)
}

func (c *Conn) writeControl(opcode byte, payload []byte) error {
	c.lock()
	defer c.unlock()
	return c.writeFrame(opcode, payload)
}

func (c *Conn) writeFrame(opcode byte, payload []byte) error {
	h := []byte{0x80 | opcode}
	maskBit := byte(0)
	if c.asClient {
		maskBit = 0x80
	}
	l := len(payload)
	switch {
	case l < 126:
		h = append(h, maskBit|byte(l))
	case l <= 0xFFFF:
		h = append(h, maskBit|126)
		var b [2]byte
		binary.BigEndian.PutUint16(b[:], uint16(l))
		h = append(h, b[:]...)
	default:
		h = append(h, maskBit|127)
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(l))
		h = append(h, b[:]...)
	}
	if c.asClient {
		// 掩码必须随机；此处使用时间戳熵源即可（代理场景无安全敏感）
		var m [4]byte
		fillRandom(m[:])
		h = append(h, m[:]...)
		buf := make([]byte, l)
		for i := range payload {
			buf[i] = payload[i] ^ m[i%4]
		}
		h = append(h, buf...)
		_, err := c.conn.Write(h)
		return err
	}
	if _, err := c.conn.Write(h); err != nil {
		return err
	}
	_, err := c.conn.Write(payload)
	return err
}

// fillRandom 填充随机字节（WS 掩码与握手 Key 都要求不可预测，用 crypto/rand；
// 早期版本用固定种子的 LCG，等于每帧掩码都相同）。
func fillRandom(b []byte) {
	if _, err := rand.Read(b); err != nil {
		// crypto/rand 不可用属于系统级异常，退化为时间戳熵源，保证连接还能建立
		x := uint32(time.Now().UnixNano())
		for i := range b {
			x = x*1664525 + 1013904223
			b[i] = byte(x >> 24)
		}
	}
}

// RespondAccept 服务端握手应答（ Hijack 后手动写 101）。
func RespondAccept(w io.Writer, key string) error {
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + AcceptKey(key) + "\r\n\r\n"
	_, err := io.WriteString(w, resp)
	return err
}

// DialClient 作为 WS 客户端向 PVE 发起握手。
func DialClient(host, httpPath, cookie string) (*Conn, error) {
	conn, err := dialTLS(host)
	if err != nil {
		return nil, err
	}
	keyB := make([]byte, 16)
	fillRandom(keyB)
	key := base64.StdEncoding.EncodeToString(keyB)
	req := "GET " + httpPath + " HTTP/1.1\r\n" +
		"Host: " + host + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + key + "\r\n" +
		"Sec-WebSocket-Version: 13\r\n" +
		"Cookie: PVEAuthCookie=" + cookie + "\r\n\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	status, err := readHTTPHeader(br)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if !strings.Contains(status, "101") {
		conn.Close()
		return nil, fmt.Errorf("PVE WebSocket 握手失败: %s", strings.TrimSpace(status))
	}
	return NewConn(conn, br, true), nil
}

// readHTTPHeader 读取到响应头结束，返回状态行。
func readHTTPHeader(br *bufio.Reader) (string, error) {
	var status string
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return "", err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if status == "" {
			status = trimmed
		}
		if trimmed == "" {
			return status, nil
		}
	}
}
