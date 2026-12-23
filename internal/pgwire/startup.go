package pgwire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
)

const (
	sslRequest    = 80877103
	gssRequest    = 80877104
	cancelRequest = 80877102

	maxStartupLength = 10000 // the server's own limit
	protocolMajor    = 3
)

// startupPacket is the first message on a connection, which has no type byte.
type startupPacket struct {
	code uint32
	body []byte
}

var errStartup = errors.New("invalid startup message")

func readStartup(r io.Reader) (startupPacket, error) {
	var header [8]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return startupPacket{}, err
	}
	length := binary.BigEndian.Uint32(header[:4])
	if length < uint32(len(header)) || length > maxStartupLength {
		return startupPacket{}, errStartup
	}
	body := make([]byte, length-uint32(len(header)))
	if _, err := io.ReadFull(r, body); err != nil {
		return startupPacket{}, err
	}
	return startupPacket{code: binary.BigEndian.Uint32(header[4:]), body: body}, nil
}

func (p startupPacket) encode() []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(len(p.body)+8))
	out = binary.BigEndian.AppendUint32(out, p.code)
	return append(out, p.body...)
}

type param struct{ key, value string }

type startupParams []param

func (p startupPacket) params() (startupParams, error) {
	if p.code>>16 != protocolMajor {
		return nil, errStartup
	}
	var params startupParams
	rest := p.body
	for {
		key, after, ok := bytes.Cut(rest, []byte{0})
		if !ok {
			return nil, errStartup
		}
		if len(key) == 0 {
			return params, nil
		}
		value, after, ok := bytes.Cut(after, []byte{0})
		if !ok {
			return nil, errStartup
		}
		params = append(params, param{string(key), string(value)})
		rest = after
	}
}

func (p *startupPacket) setParams(params startupParams) {
	p.body = nil
	for _, kv := range params {
		p.body = append(append(p.body, kv.key...), 0)
		p.body = append(append(p.body, kv.value...), 0)
	}
	p.body = append(p.body, 0)
}

func (p startupParams) get(key string) string {
	for _, kv := range p {
		if kv.key == key {
			return kv.value
		}
	}
	return ""
}

func (p *startupParams) appendOption(option string) {
	if option == "" {
		return
	}
	for i := range *p {
		if (*p)[i].key == "options" {
			(*p)[i].value += " " + option
			return
		}
	}
	*p = append(*p, param{"options", option})
}
