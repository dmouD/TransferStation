// 上游 SSE 原始帧边界由原生 Responses 与适配入口共用。只在读完分隔空行、校验
// 授权回显及长度后交付 data，不能因网络分片、读取错误或 EOF 自动补出终态。
package station

import (
	"bufio"
	"bytes"
	"io"
)

// 各协议对上游原始 SSE 采用相同的单帧和整场字节上限。多个合法小帧也必须受总量约束。
const (
	sseFrameLimit = 32 << 20
	sseTotalLimit = 64 << 20
)

// sseReader 的缓冲在本连接内复用。frameLimit 以字节计，涵盖字段名、注释、未知行、
// 换行及分隔空行。不能只限制 JSON，否则解析前丢弃的字段会绕过单帧预算。
type sseReader struct {
	in         *bufio.Reader
	secret     []byte
	buf        []byte
	frameLimit int
}

// newSSEReader 在任何字段被丢弃前限制整场读取量。终态的分隔空行恰好落在上限内仍有效，
// 超出时视同断流，不能从预算之外继续寻找用量或响应编号。
func newSSEReader(body io.Reader, secret []byte) *sseReader {
	in := bufio.NewReaderSize(io.LimitReader(body, sseTotalLimit), 32<<10)
	return &sseReader{in: in, secret: secret, frameLimit: sseFrameLimit}
}

// line 将跨缓冲区的长行暂存在已收 data 之后，包含末尾 LF 以精确计算原始长度。
// 只有完整的一行才可用于授权回显检查。剩余预算不足时立即停读，不再等末尾空行。
func (r *sseReader) line(remaining int) []byte {
	start := len(r.buf)
	for remaining > 0 {
		part, err := r.in.ReadSlice('\n')
		if len(part) > remaining || err != nil && err != bufio.ErrBufferFull {
			return nil
		}
		// 常见的短行直接借用读取缓冲，next 会在下一次读取前复制事件名或正文。
		if err == nil && len(r.buf) == start {
			return part
		}
		remaining -= len(part)
		r.buf = append(r.buf, part...)
		if err == nil {
			raw := r.buf[start:]
			r.buf = r.buf[:start]
			return raw
		}
	}
	return nil
}

// next 返回一帧，data 在下次读取前有效。nil 数据表示不含 data 的心跳，空 data
// 仍交给译码器验证。ok 为 false 表示流中断或违规，调用方不能尝试从下个事件恢复。
func (r *sseReader) next() (event string, data []byte, ok bool) {
	// 个别大事件不得将连接后续的小帧缓冲长期撑到单帧上限。
	if cap(r.buf) > 1<<20 {
		r.buf = nil
	}
	r.buf = r.buf[:0]
	remaining := r.frameLimit
	seenEvent := false
	for {
		raw := r.line(remaining)
		if raw == nil || bytes.Contains(raw, r.secret) {
			return "", nil, false
		}
		line := bytes.TrimSuffix(raw[:len(raw)-1], []byte("\r"))
		if len(line) == 0 {
			if remaining == r.frameLimit {
				continue // 多余的帧间空行不产生心跳，仍由外层整场预算计数。
			}
			if event == "error" {
				return "", nil, false
			}
			if len(r.buf) == 0 {
				return event, nil, event == "" || event == "message" || event == "ping"
			}
			return event, r.buf[:len(r.buf)-1], true
		}
		remaining -= len(raw)
		field, value, _ := bytes.Cut(line, []byte(":"))
		// SSE 仅允许去除冒号后的一个空格，空的 event 字段同样占用唯一一次声明。
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "event":
			if seenEvent || len(value) > 180 || bytes.IndexByte(value, '\r') >= 0 {
				return "", nil, false
			}
			event, seenEvent = string(value), true
		case "data":
			r.buf = append(r.buf, value...)
			r.buf = append(r.buf, '\n')
		}
	}
}

// writeEvent 只重发已验证的事件名和数据，保留每个 data 行的换行语义，
// 不向客户转交上游的注释、重试指令和游标。
func writeEvent(w io.Writer, event string, data []byte) error {
	if event != "" {
		if _, err := io.WriteString(w, "event: "+event+"\n"); err != nil {
			return err
		}
	}
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		if _, err := io.WriteString(w, "data: "); err != nil {
			return err
		}
		if _, err := w.Write(line); err != nil {
			return err
		}
		if _, err := io.WriteString(w, "\n"); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "\n")
	return err
}
