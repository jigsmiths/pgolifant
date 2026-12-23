package pgwire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"testing"
)

func cstr(parts ...string) []byte {
	var b []byte
	for _, p := range parts {
		b = append(append(b, p...), 0)
	}
	return b
}

func rowDescription(columns ...string) []byte {
	b := binary.BigEndian.AppendUint16(nil, uint16(len(columns)))
	for _, c := range columns {
		b = append(append(b, cstr(c)...), make([]byte, 18)...)
	}
	return b
}

func dataRow(value string) []byte {
	b := binary.BigEndian.AppendUint16(nil, 1)
	b = binary.BigEndian.AppendUint32(b, uint32(len(value)))
	return append(b, value...)
}

type exchange struct {
	*tracker
	got []Batch
}

func newExchange() *exchange {
	e := &exchange{}
	e.tracker = newTracker("app", "bob", func(b Batch) { e.got = append(e.got, b) })
	return e
}

func (e *exchange) server(kind byte, body []byte) {
	if e.wantsFromServer(kind) {
		e.fromServer(kind, body)
	}
}

func TestSimpleQuery(t *testing.T) {
	e := newExchange()
	e.server(msgReadyForQuery, []byte{'I'})
	e.fromClient(msgQuery, cstr("select 1"))
	e.server(msgRowDescription, rowDescription("a"))
	e.server(msgDataRow, dataRow("secret"))
	e.server(msgCommandComplete, cstr("SELECT 1"))
	e.server(msgReadyForQuery, []byte{'I'})

	if len(e.got) != 1 {
		t.Fatalf("got %d statements", len(e.got))
	}
	s := e.got[0]
	if s.SQL != "select 1" || !s.HasRows || s.Rows != 1 || s.Database != "app" || s.User != "bob" || len(s.Plans) != 0 {
		t.Errorf("got %+v", s)
	}
}

func TestPlanAmongOtherStatements(t *testing.T) {
	e := newExchange()
	e.fromClient(msgQuery, cstr("select 1; explain select 1; select 2"))
	for _, plan := range []bool{false, true, false} {
		if plan {
			e.server(msgRowDescription, rowDescription(planColumn))
			e.server(msgDataRow, dataRow("Result"))
			e.server(msgDataRow, dataRow("  Output: 1"))
			e.server(msgCommandComplete, cstr("EXPLAIN"))
			continue
		}
		e.server(msgRowDescription, rowDescription("a"))
		e.server(msgDataRow, dataRow("secret"))
		e.server(msgCommandComplete, cstr("SELECT 1"))
	}
	e.server(msgReadyForQuery, []byte{'I'})
	if len(e.got) != 1 || !slices.Equal(e.got[0].Plans, []string{"Result\n  Output: 1"}) {
		t.Errorf("got %+v", e.got)
	}
}

func TestRowsNamedLikeAPlanAreNotKept(t *testing.T) {
	e := newExchange()
	e.fromClient(msgQuery, cstr(`select secret as "QUERY PLAN" from t`))
	e.server(msgRowDescription, rowDescription(planColumn))
	e.server(msgDataRow, dataRow("secret"))
	e.server(msgCommandComplete, cstr("SELECT 1"))
	e.server(msgReadyForQuery, []byte{'I'})
	if len(e.got) != 1 || len(e.got[0].Plans) != 0 {
		t.Errorf("got %+v", e.got)
	}
}

func TestExtendedProtocol(t *testing.T) {
	e := newExchange()
	e.fromClient(msgParse, append(cstr("s1", "select $1"), 0, 0))
	e.fromClient(msgSync, nil)
	e.fromClient(msgBind, cstr("p1", "s1"))
	e.fromClient(msgExecute, append(cstr("p1"), 0, 0, 0, 0))
	e.fromClient(msgSync, nil)
	e.fromClient(msgQuery, cstr("select 2"))

	e.server(msgReadyForQuery, []byte{'I'})
	if len(e.got) != 0 {
		t.Fatalf("a prepare without an execute was recorded: %+v", e.got)
	}
	e.server(msgCommandComplete, cstr("SELECT 5"))
	e.server(msgReadyForQuery, []byte{'I'})
	e.server(msgCommandComplete, cstr("SELECT 7"))
	e.server(msgReadyForQuery, []byte{'I'})
	if len(e.got) != 2 || e.got[0].SQL != "select $1" || e.got[0].Rows != 5 || e.got[1].SQL != "select 2" || e.got[1].Rows != 7 {
		t.Errorf("got %+v", e.got)
	}
}

func TestErrorAndInterrupt(t *testing.T) {
	e := newExchange()
	e.fromClient(msgQuery, cstr("bad"))
	e.server(msgError, append(cstr("SERROR", "C42601", "Msyntax error"), 0))
	e.server(msgReadyForQuery, []byte{'I'})
	e.fromClient(msgQuery, cstr("select pg_sleep(100)"))
	e.interrupt()

	if len(e.got) != 2 {
		t.Fatalf("got %+v", e.got)
	}
	if e.got[0].ErrorCode != "42601" || e.got[0].ErrorMessage != "syntax error" || e.got[0].Interrupted {
		t.Errorf("got %+v", e.got[0])
	}
	if !e.got[1].Interrupted {
		t.Errorf("got %+v", e.got[1])
	}
}

func TestStartupOptionsComeLast(t *testing.T) {
	const version = protocolMajor << 16
	for _, tt := range []struct {
		name, want string
		params     startupParams
	}{
		{"added", "-c ro=on", startupParams{{"user", "bob"}}},
		{"appended", "-c ro=off -c ro=on", startupParams{{"options", "-c ro=off"}, {"user", "bob"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := startupPacket{code: version}
			tt.params.appendOption("-c ro=on")
			p.setParams(tt.params)

			read, err := readStartup(bytes.NewReader(p.encode()))
			if err != nil {
				t.Fatal(err)
			}
			got, err := read.params()
			if err != nil || got.get("options") != tt.want || got.get("user") != "bob" {
				t.Errorf("got %v, %v", got, err)
			}
		})
	}
}

func TestBrokenStartupIsRejected(t *testing.T) {
	for _, in := range [][]byte{{0, 0, 0, 1, 0, 3, 0, 0}, {255, 255, 255, 255, 0, 3, 0, 0}} {
		if _, err := readStartup(bytes.NewReader(in)); err == nil {
			t.Errorf("%v was accepted", in)
		}
	}
	for _, body := range []string{"", "user", "user\x00bob"} {
		if _, err := (startupPacket{code: protocolMajor << 16, body: []byte(body)}).params(); err == nil {
			t.Errorf("%q was accepted", body)
		}
	}
}

func TestHideChannelBinding(t *testing.T) {
	sasl := func(mechanisms ...string) []byte {
		return append(append([]byte{0, 0, 0, authSASL}, cstr(mechanisms...)...), 0)
	}
	if got := hideChannelBinding(sasl(scramPlus, "SCRAM-SHA-256")); !bytes.Equal(got, sasl("SCRAM-SHA-256")) {
		t.Errorf("got %q", got)
	}
	ok := []byte{0, 0, 0, 0}
	if got := hideChannelBinding(ok); !bytes.Equal(got, ok) {
		t.Errorf("got %q", got)
	}
}

func TestRelayPassesBytesThrough(t *testing.T) {
	big := bytes.Repeat([]byte("x"), 3*bufferSize)
	in := slices.Concat(message(msgDataRow, big), message(msgCommandComplete, cstr("SELECT 1")), message('N', nil))
	var out bytes.Buffer
	e := newExchange()
	if err := relay(&out, bytes.NewReader(in), e.wantsFromServer, e.fromServer); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), in) {
		t.Error("the relayed bytes differ")
	}
}
