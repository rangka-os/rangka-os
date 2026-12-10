package valkey

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
)

// Limits on what the reader accepts from a server, so a wrong or hostile endpoint cannot make the kernel allocate
// without bound (the cache stores at most MaxValue bytes per entry, contract 0136 §2).
const (
	maxBulk  = 64 << 20 // one bulk string
	maxArray = 1 << 20  // elements of one array
	maxDepth = 8        // nested arrays
	maxLine  = 64 << 10 // a simple string, error or integer line
)

// Kind is the RESP2 type of a reply.
type Kind byte

const (
	KindString  Kind = '+'
	KindError   Kind = '-'
	KindInteger Kind = ':'
	KindBulk    Kind = '$'
	KindArray   Kind = '*'
)

// Reply is one RESP2 reply. Nil is set for a null bulk string or a null array.
type Reply struct {
	Kind  Kind
	Str   string // simple string, error text or bulk bytes
	Int   int64
	Nil   bool
	Array []Reply
}

// Error is an error reply of the server (-ERR …, -WRONGPASS …). The connection stays usable after one.
type Error struct{ Msg string }

func (e *Error) Error() string { return "valkey: " + e.Msg }

// ErrProtocol is a reply the client cannot read; the connection is dropped.
var ErrProtocol = errors.New("valkey: protocol error")

// writeCommand writes args as a RESP array of bulk strings.
func writeCommand(w *bufio.Writer, args []any) error {
	w.WriteByte('*')
	w.WriteString(strconv.Itoa(len(args)))
	w.WriteString("\r\n")
	for _, a := range args {
		var b []byte
		switch v := a.(type) {
		case string:
			b = []byte(v)
		case []byte:
			b = v
		case int:
			b = strconv.AppendInt(nil, int64(v), 10)
		case int64:
			b = strconv.AppendInt(nil, v, 10)
		default:
			return fmt.Errorf("valkey: argument of type %T", a)
		}
		w.WriteByte('$')
		w.WriteString(strconv.Itoa(len(b)))
		w.WriteString("\r\n")
		w.Write(b)
		w.WriteString("\r\n")
	}
	return nil
}

// readLine reads one CRLF-terminated line without the CRLF.
func readLine(r *bufio.Reader) (string, error) {
	var buf []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		if err != nil {
			return "", err
		}
		buf = append(buf, chunk...)
		if len(buf) > maxLine {
			return "", ErrProtocol
		}
		if !isPrefix {
			return string(buf), nil
		}
	}
}

// readReply reads one reply. An error reply is returned as a Reply of KindError (callers turn it into *Error).
func readReply(r *bufio.Reader) (Reply, error) { return readDepth(r, 0) }

func readDepth(r *bufio.Reader, depth int) (Reply, error) {
	if depth > maxDepth {
		return Reply{}, ErrProtocol
	}
	line, err := readLine(r)
	if err != nil {
		return Reply{}, err
	}
	if line == "" {
		return Reply{}, ErrProtocol
	}
	k, rest := Kind(line[0]), line[1:]
	switch k {
	case KindString, KindError:
		return Reply{Kind: k, Str: rest}, nil
	case KindInteger:
		n, err := strconv.ParseInt(rest, 10, 64)
		if err != nil {
			return Reply{}, ErrProtocol
		}
		return Reply{Kind: k, Int: n}, nil
	case KindBulk:
		n, err := strconv.Atoi(rest)
		if err != nil || n < -1 || n > maxBulk {
			return Reply{}, ErrProtocol
		}
		if n == -1 {
			return Reply{Kind: k, Nil: true}, nil
		}
		b := make([]byte, n+2)
		if _, err := io.ReadFull(r, b); err != nil {
			return Reply{}, err
		}
		if b[n] != '\r' || b[n+1] != '\n' {
			return Reply{}, ErrProtocol
		}
		return Reply{Kind: k, Str: string(b[:n])}, nil
	case KindArray:
		n, err := strconv.Atoi(rest)
		if err != nil || n < -1 || n > maxArray {
			return Reply{}, ErrProtocol
		}
		if n == -1 {
			return Reply{Kind: k, Nil: true}, nil
		}
		arr := make([]Reply, 0, min(n, 1024))
		for i := 0; i < n; i++ {
			e, err := readDepth(r, depth+1)
			if err != nil {
				return Reply{}, err
			}
			arr = append(arr, e)
		}
		return Reply{Kind: k, Array: arr}, nil
	}
	return Reply{}, ErrProtocol
}

// ReadCommand reads one command as a client sends it (an array of bulk strings), for test servers.
func ReadCommand(r *bufio.Reader) ([]string, error) {
	rep, err := readReply(r)
	if err != nil {
		return nil, err
	}
	if rep.Kind != KindArray || rep.Nil {
		return nil, ErrProtocol
	}
	out := make([]string, len(rep.Array))
	for i, a := range rep.Array {
		if a.Kind != KindBulk || a.Nil {
			return nil, ErrProtocol
		}
		out[i] = a.Str
	}
	return out, nil
}
