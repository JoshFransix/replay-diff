package gateway

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strconv"
	"strings"
	"sync"
)

const maxSQL = 1 << 20

// framer cuts a byte stream into PostgreSQL messages. It keeps at most maxSQL bytes of
// a body, so a large COPY or result costs no memory.
type framer struct {
	head []byte
	kind byte
	left int
	body []byte
}

func (f *framer) feed(p []byte, emit func(kind byte, body []byte)) error {
	for len(p) > 0 {
		if len(f.head) < 5 {
			n := min(5-len(f.head), len(p))
			f.head = append(f.head, p[:n]...)
			p = p[n:]
			if len(f.head) < 5 {
				return nil
			}
			size := binary.BigEndian.Uint32(f.head[1:])
			if size < 4 || size > 1<<30 {
				return errors.New("message size out of range")
			}
			f.kind, f.left, f.body = f.head[0], int(size)-4, nil
		}
		n := min(f.left, len(p))
		if keep := min(n, maxSQL-len(f.body)); keep > 0 && f.kind != 'D' && f.kind != 'd' {
			f.body = append(f.body, p[:keep]...)
		}
		f.left -= n
		p = p[n:]
		if f.left == 0 {
			emit(f.kind, f.body)
			f.head, f.body = f.head[:0], nil
		}
	}
	return nil
}

type pgPortal struct {
	sql string
	ran bool
}

// pgItem is a message from the app that the server still has to answer.
type pgItem struct {
	kind   byte
	sql    string
	portal *pgPortal
	rows   int64
	err    string
	// counts is false for background queries and for messages that run nothing. Those
	// do not hold up a step.
	counts bool
}

// pgSession follows one connection. It works on copies of the bytes, so a mistake here
// can lose a query from the record but cannot change what the app sees.
type pgSession struct {
	rec *recorder

	mu         sync.Mutex
	app, db    framer
	statements map[string]string
	portals    map[string]*pgPortal
	pending    []pgItem
	counting   int // how many of pending hold up the step
	signedIn   bool
	refusal    string
	busy       bool
	stopped    bool
}

func newPGSession(rec *recorder) *pgSession {
	s := &pgSession{rec: rec, statements: map[string]string{}, portals: map[string]*pgPortal{}}
	s.setBusy(true) // until the sign-in is done
	return s
}

func (s *pgSession) setBusy(busy bool) {
	if s.busy == busy {
		return
	}
	s.busy = busy
	if busy {
		s.rec.begin()
	} else {
		s.rec.end()
	}
}

func (s *pgSession) fromApp(p []byte) { s.follow(&s.app, p, s.appMessage) }
func (s *pgSession) fromDB(p []byte)  { s.follow(&s.db, p, s.dbMessage) }

func (s *pgSession) follow(f *framer, p []byte, emit func(byte, []byte)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	if err := f.feed(p, emit); err != nil {
		s.stopped = true
		s.pending = nil
		s.rec.problem("a PostgreSQL connection could not be read, its later queries are missing from the record")
	}
	s.setBusy(!s.stopped && (!s.signedIn || s.counting > 0))
}

func (s *pgSession) appMessage(kind byte, body []byte) {
	item := pgItem{kind: kind}
	switch kind {
	case 'Q':
		item.sql, _ = cstring(body)
	case 'P':
		name, rest := cstring(body)
		item.sql, _ = cstring(rest)
		s.statements[name] = item.sql
	case 'B':
		portal, rest := cstring(body)
		statement, _ := cstring(rest)
		item.sql = s.statements[statement]
		s.portals[portal] = &pgPortal{sql: item.sql}
	case 'E':
		name, _ := cstring(body)
		item.portal = s.portals[name]
		if item.portal == nil {
			// Opened in SQL with DECLARE. The name is all there is.
			item.portal = &pgPortal{sql: "portal " + name}
			s.portals[name] = item.portal
		}
		item.sql = item.portal.sql
	case 'C':
		if len(body) > 0 {
			name, _ := cstring(body[1:])
			if body[0] == 'S' {
				delete(s.statements, name)
			} else {
				delete(s.portals, name)
			}
		}
	case 'D', 'S', 'F':
	default:
		return
	}
	item.counts = kind == 'F' || item.sql != "" && !s.rec.isBackground(queryKey(item.sql))
	if item.counts {
		s.counting++
	}
	s.pending = append(s.pending, item)
}

func (s *pgSession) dbMessage(kind byte, body []byte) {
	switch kind {
	case '1':
		s.answered('P')
	case '2':
		s.answered('B')
	case '3':
		s.answered('C')
	case 'T', 'n':
		s.answered('D')
	case 'C':
		tag, _ := cstring(body)
		s.executed(tagRows(tag))
	case 'I', 's':
		s.executed(0)
	case 'E':
		s.failed(pgError(body))
	case 'Z':
		s.ready()
	}
}

func (s *pgSession) front() *pgItem {
	if len(s.pending) == 0 {
		return nil
	}
	return &s.pending[0]
}

func (s *pgSession) pop() pgItem {
	i := s.pending[0]
	s.pending = s.pending[1:]
	if i.counts {
		s.counting--
	}
	return i
}

func (s *pgSession) answered(kind byte) {
	if i := s.front(); i != nil && i.kind == kind {
		s.pop()
	}
}

func (s *pgSession) executed(rows int64) {
	i := s.front()
	if i == nil {
		return
	}
	switch i.kind {
	case 'Q':
		// One message can hold several statements. It is recorded once, at the end.
		i.rows += rows
	case 'E':
		// Fetching a large result in parts sends Execute again for the same portal.
		if !i.portal.ran {
			i.portal.ran = true
			s.rec.query(Query{SQL: i.sql, Rows: rows})
		}
		s.pop()
	}
}

func (s *pgSession) failed(reason string) {
	if !s.signedIn {
		s.refusal = reason
		return
	}
	i := s.front()
	if i == nil {
		return
	}
	switch i.kind {
	case 'Q':
		i.err = reason
	case 'P', 'B', 'E':
		s.rec.query(Query{SQL: i.sql, Error: reason})
	case 'S':
		s.rec.query(Query{SQL: "COMMIT", Error: reason})
	}
	// The server now ignores everything up to the next Sync, and ready drops it.
}

func (s *pgSession) ready() {
	if !s.signedIn {
		s.signedIn = true
		return
	}
	for len(s.pending) > 0 {
		i := s.pop()
		if i.kind == 'Q' {
			s.rec.query(Query{SQL: i.sql, Rows: i.rows, Error: i.err})
		}
		if i.kind == 'Q' || i.kind == 'S' || i.kind == 'F' {
			return
		}
	}
}

func (s *pgSession) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stopped {
		s.stopped = true
		for _, i := range s.pending {
			if i.kind == 'Q' || i.kind == 'E' {
				s.rec.query(Query{SQL: i.sql, Rows: i.rows, Error: "the connection closed before it finished"})
			}
		}
		switch {
		case s.signedIn:
		case s.refusal != "":
			s.rec.problem("PostgreSQL refused a connection: " + s.refusal)
		default:
			s.rec.problem("the app closed a PostgreSQL connection before it signed in. A readiness check does this. If the app cannot connect, look for channel_binding=require, which is not supported")
		}
	}
	s.setBusy(false)
}

// cstring cuts at the first zero byte. A body that was cut short may not have one.
func cstring(b []byte) (string, []byte) {
	text, rest, _ := bytes.Cut(b, []byte{0})
	return strings.ToValidUTF8(string(text), "?"), rest
}

// tagRows reads the count from tags such as "SELECT 3" and "INSERT 0 1".
func tagRows(tag string) int64 {
	n, err := strconv.ParseInt(tag[strings.LastIndexByte(tag, ' ')+1:], 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func pgError(body []byte) string {
	var code, message string
	for len(body) > 0 && body[0] != 0 {
		field := body[0]
		var text string
		text, body = cstring(body[1:])
		switch field {
		case 'C':
			code = text
		case 'M':
			message = text
		}
	}
	return strings.TrimSpace(code + " " + message)
}
