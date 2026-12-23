package pgwire

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

type Batch struct {
	SQL          string
	Database     string
	User         string
	StartedAt    time.Time
	Duration     time.Duration
	Rows         int64
	HasRows      bool
	Plans        []string
	ErrorCode    string
	ErrorMessage string
	Interrupted  bool
}

type Proxy struct {
	Dial func(context.Context) (net.Conn, error)
	// Options are added to the startup message after the client's own, so they win.
	Options string
	Record  func(Batch)
}

func (p *Proxy) Serve(ctx context.Context, l net.Listener) error {
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		client, err := l.Accept()
		if errors.Is(err, net.ErrClosed) {
			return nil
		}
		if err != nil {
			return err
		}
		wg.Go(func() {
			defer func() { _ = client.Close() }()
			p.handle(ctx, client)
		})
	}
}

const cancelTimeout = 10 * time.Second

func (p *Proxy) handle(ctx context.Context, client net.Conn) {
	for {
		packet, err := readStartup(client)
		if err != nil {
			return
		}
		switch packet.code {
		case sslRequest, gssRequest:
			if _, err := client.Write([]byte{'N'}); err != nil {
				return
			}
		case cancelRequest:
			p.cancel(ctx, packet)
			return
		default:
			p.session(ctx, client, packet)
			return
		}
	}
}

func (p *Proxy) cancel(ctx context.Context, packet startupPacket) {
	server, err := p.Dial(ctx)
	if err != nil {
		return
	}
	defer func() { _ = server.Close() }()
	if _, err := server.Write(packet.encode()); err != nil {
		return
	}
	// The server closes the connection once it has handled the request.
	_ = server.SetReadDeadline(time.Now().Add(cancelTimeout))
	_, _ = io.Copy(io.Discard, server)
}

func (p *Proxy) session(ctx context.Context, client net.Conn, packet startupPacket) {
	params, err := packet.params()
	if err != nil {
		sendFatal(client, err.Error())
		return
	}
	params.appendOption(p.Options)
	packet.setParams(params)

	server, err := p.Dial(ctx)
	if err != nil {
		sendFatal(client, err.Error())
		return
	}
	defer func() { _ = server.Close() }()
	if _, err := server.Write(packet.encode()); err != nil {
		sendFatal(client, err.Error())
		return
	}

	t := newTracker(params.get("database"), params.get("user"), p.Record)
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() { _ = server.Close() }()
		_ = relay(server, client, t.wantsFromClient, t.fromClient)
	})
	_ = relay(client, server, t.wantsFromServer, t.fromServer)
	_ = client.Close()
	wg.Wait()
	t.interrupt()
}

const (
	bufferSize = 64 << 10
	headerSize = 5
)

var errMessageLength = errors.New("invalid message length")

func relay(dst io.Writer, src io.Reader, wants func(byte) bool, handle func(byte, []byte) []byte) error {
	r := bufio.NewReaderSize(src, bufferSize)
	w := bufio.NewWriterSize(dst, bufferSize)
	defer func() { _ = w.Flush() }()

	var header [headerSize]byte
	for {
		if _, err := io.ReadFull(r, header[:]); err != nil {
			return err
		}
		kind := header[0]
		length := int64(binary.BigEndian.Uint32(header[1:])) - 4
		if length < 0 {
			return errMessageLength
		}
		if wants(kind) {
			body := make([]byte, length)
			if _, err := io.ReadFull(r, body); err != nil {
				return err
			}
			if _, err := w.Write(message(kind, handle(kind, body))); err != nil {
				return err
			}
		} else {
			if _, err := w.Write(header[:]); err != nil {
				return err
			}
			if _, err := io.CopyN(w, r, length); err != nil {
				return err
			}
		}
		if r.Buffered() == 0 {
			if err := w.Flush(); err != nil {
				return err
			}
		}
	}
}

func message(kind byte, body []byte) []byte {
	out := make([]byte, 0, headerSize+len(body))
	out = append(out, kind)
	out = binary.BigEndian.AppendUint32(out, uint32(len(body)+4))
	return append(out, body...)
}

func sendFatal(client net.Conn, text string) {
	var body []byte
	for _, field := range []string{"SFATAL", "VFATAL", "C08001", "Molifant: " + text} {
		body = append(append(body, field...), 0)
	}
	_, _ = client.Write(message(msgError, append(body, 0)))
}
