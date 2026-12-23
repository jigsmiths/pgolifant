package pgwire

import (
	"bytes"
	"encoding/binary"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	msgQuery        = 'Q'
	msgParse        = 'P'
	msgBind         = 'B'
	msgExecute      = 'E'
	msgSync         = 'S'
	msgFunctionCall = 'F'

	msgAuthentication  = 'R'
	msgRowDescription  = 'T'
	msgDataRow         = 'D'
	msgCommandComplete = 'C'
	msgError           = 'E'
	msgReadyForQuery   = 'Z'

	authSASL    = 10
	scramPlus   = "SCRAM-SHA-256-PLUS"
	planColumn  = "QUERY PLAN"
	explainDone = "EXPLAIN"
)

type unit struct {
	sql   []string
	batch Batch
}

type tracker struct {
	mu       sync.Mutex
	database string
	user     string
	record   func(Batch)

	waiting       []*unit
	openUntilSync *unit
	lastDone      time.Time

	prepared map[string]string
	portals  map[string]string

	maybePlan bool
	planRows  []string
}

func newTracker(database, user string, record func(Batch)) *tracker {
	if database == "" {
		database = user
	}
	return &tracker{
		database: database, user: user, record: record,
		prepared: map[string]string{}, portals: map[string]string{},
	}
}

func (t *tracker) wantsFromClient(kind byte) bool {
	switch kind {
	case msgQuery, msgParse, msgBind, msgExecute, msgSync, msgFunctionCall:
		return true
	}
	return false
}

func (t *tracker) fromClient(kind byte, body []byte) []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	first, rest := cutString(body)
	switch kind {
	case msgQuery:
		t.begin().sql = []string{first}
	case msgFunctionCall:
		t.begin()
	case msgParse:
		t.beginExtended()
		t.prepared[first], _ = cutString(rest)
	case msgBind:
		t.beginExtended()
		name, _ := cutString(rest)
		t.portals[first] = t.prepared[name]
	case msgExecute:
		u := t.beginExtended()
		u.sql = append(u.sql, t.portals[first])
	case msgSync:
		t.beginExtended()
		t.openUntilSync = nil
	}
	return body
}

func (t *tracker) begin() *unit {
	u := &unit{batch: Batch{Database: t.database, User: t.user, StartedAt: time.Now()}}
	t.waiting = append(t.waiting, u)
	return u
}

func (t *tracker) beginExtended() *unit {
	if t.openUntilSync == nil {
		t.openUntilSync = t.begin()
	}
	return t.openUntilSync
}

func (t *tracker) wantsFromServer(kind byte) bool {
	switch kind {
	case msgAuthentication, msgRowDescription, msgCommandComplete, msgError, msgReadyForQuery:
		return true
	case msgDataRow:
		t.mu.Lock()
		defer t.mu.Unlock()
		return t.maybePlan
	}
	return false
}

func (t *tracker) fromServer(kind byte, body []byte) []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch kind {
	case msgAuthentication:
		return hideChannelBinding(body)
	case msgRowDescription:
		t.maybePlan, t.planRows = isPlan(body), nil
	case msgDataRow:
		t.planRows = append(t.planRows, firstColumn(body))
	case msgCommandComplete:
		t.commandComplete(body)
	case msgError:
		t.fail(body)
	case msgReadyForQuery:
		t.maybePlan, t.planRows = false, nil
		if len(t.waiting) > 0 {
			t.finish(time.Now())
		}
	}
	return body
}

func (t *tracker) commandComplete(body []byte) {
	tag, _ := cutString(body)
	if len(t.waiting) > 0 {
		s := &t.waiting[0].batch
		if t.maybePlan && tag == explainDone {
			s.Plans = append(s.Plans, strings.Join(t.planRows, "\n"))
		}
		if rows, err := strconv.ParseInt(tag[strings.LastIndexByte(tag, ' ')+1:], 10, 64); err == nil {
			s.Rows, s.HasRows = rows, true
		}
	}
	t.maybePlan, t.planRows = false, nil
}

func (t *tracker) fail(body []byte) {
	t.maybePlan, t.planRows = false, nil
	if len(t.waiting) == 0 || t.waiting[0].batch.ErrorCode != "" {
		return
	}
	s := &t.waiting[0].batch
	for len(body) > 1 {
		field := body[0]
		var value string
		value, body = cutString(body[1:])
		switch field {
		case 'C':
			s.ErrorCode = value
		case 'M':
			s.ErrorMessage = value
		}
	}
}

func (t *tracker) finish(now time.Time) {
	u := t.waiting[0]
	t.waiting = t.waiting[1:]

	// In a pipeline, a unit is sent before the server is free to start on it.
	if t.lastDone.After(u.batch.StartedAt) {
		u.batch.StartedAt = t.lastDone
	}
	t.lastDone = now
	u.batch.Duration = now.Sub(u.batch.StartedAt)
	u.batch.SQL = strings.Join(u.sql, ";\n")
	if strings.TrimSpace(u.batch.SQL) != "" {
		t.record(u.batch)
	}
}

func (t *tracker) interrupt() {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	for len(t.waiting) > 0 {
		t.waiting[0].batch.Interrupted = true
		t.finish(now)
	}
}

// hideChannelBinding removes SCRAM-SHA-256-PLUS, which cannot work through a proxy that ends the TLS session.
func hideChannelBinding(body []byte) []byte {
	if len(body) < 4 || binary.BigEndian.Uint32(body) != authSASL {
		return body
	}
	out := bytes.Clone(body[:4])
	for rest := body[4:]; len(rest) > 0 && rest[0] != 0; {
		var mechanism string
		mechanism, rest = cutString(rest)
		if mechanism != scramPlus {
			out = append(append(out, mechanism...), 0)
		}
	}
	return append(out, 0)
}

func isPlan(rowDescription []byte) bool {
	if len(rowDescription) < 2 || binary.BigEndian.Uint16(rowDescription) != 1 {
		return false
	}
	name, _ := cutString(rowDescription[2:])
	return name == planColumn
}

func firstColumn(dataRow []byte) string {
	const (
		columnCountSize = 2
		valueLengthSize = 4
	)
	if len(dataRow) < columnCountSize+valueLengthSize {
		return ""
	}
	length := int32(binary.BigEndian.Uint32(dataRow[columnCountSize:]))
	value := dataRow[columnCountSize+valueLengthSize:]
	if length < 0 || int(length) > len(value) {
		return ""
	}
	return string(value[:length])
}

func cutString(b []byte) (string, []byte) {
	s, rest, _ := bytes.Cut(b, []byte{0})
	return string(s), rest
}
