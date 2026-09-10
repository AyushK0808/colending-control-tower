package queue

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// RedisStream is the Redis Stream transport: XADD to publish, a consumer
// group with exactly one consumer to drain, XACK on success.
//
// It speaks RESP directly over a single connection rather than taking a
// client dependency. That is the same choice internal/doctor already makes,
// and it is deliberate: the surface used here is four commands, the whole
// product must build from a clean clone with a minimal dependency set, and a
// pooled multiplexing client would add concurrency this design explicitly
// does not want. One connection, one consumer, in order.
type RedisStream struct {
	conn   net.Conn
	rw     *bufio.ReadWriter
	stream string
	group  string
	name   string
}

const (
	// drainBatch is how many entries one XREADGROUP asks for. Larger is
	// fewer round trips; it changes nothing about the order they are handed
	// to the consumer in.
	drainBatch = 64
	// dialTimeout matches internal/doctor: an unreachable broker should fail
	// fast and say so, not hang a run.
	dialTimeout = 5 * time.Second
	// opTimeout bounds a single command. Drain does not block-wait: it reads
	// what is there and returns when the stream is empty, because ingestion
	// is a run with an end, not a daemon.
	opTimeout = 30 * time.Second
)

// NewRedisStream connects and ensures the consumer group exists.
func NewRedisStream(ctx context.Context, rawURL, stream, group, consumer string) (*RedisStream, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("queue: REDIS_URL %q is not a valid URL: %w", rawURL, err)
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(host, "6379")
	}

	var d net.Dialer
	dctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	conn, err := d.DialContext(dctx, "tcp", host)
	if err != nil {
		return nil, fmt.Errorf("queue: connecting to redis at %s — set REDIS_ENABLED=false to use the in-process transport: %w", host, err)
	}

	q := &RedisStream{
		conn:   conn,
		rw:     bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn)),
		stream: stream,
		group:  group,
		name:   consumer,
	}

	if pw, ok := u.User.Password(); ok {
		user := u.User.Username()
		if user == "" {
			user = "default"
		}
		if _, err := q.do("AUTH", user, pw); err != nil {
			conn.Close()
			return nil, fmt.Errorf("queue: authenticating to redis: %w", err)
		}
	}

	// MKSTREAM creates the stream if it does not exist. BUSYGROUP means the
	// group is already there, which is the normal case on a second run.
	if _, err := q.do("XGROUP", "CREATE", stream, group, "0", "MKSTREAM"); err != nil {
		if !strings.Contains(err.Error(), "BUSYGROUP") {
			conn.Close()
			return nil, fmt.Errorf("queue: creating consumer group %q: %w", group, err)
		}
	}
	return q, nil
}

// Name identifies the transport in the run record.
func (q *RedisStream) Name() string { return "redis-stream" }

// Publish appends a message with XADD.
func (q *RedisStream) Publish(_ context.Context, m Message) error {
	reply, err := q.do("XADD", q.stream, "*", "key", m.Key, "body", string(m.Body))
	if err != nil {
		return fmt.Errorf("queue: XADD: %w", err)
	}
	id, _ := reply.(string)
	m.ID = id
	return nil
}

// Drain reads and acknowledges every pending entry, in stream order.
//
// It reads the consumer's own unacknowledged backlog first (id "0"), so a run
// that died mid-file resumes with the work it had claimed rather than
// abandoning it, then moves on to new entries (id ">"). A message is XACKed
// only after fn returns nil.
func (q *RedisStream) Drain(ctx context.Context, fn func(context.Context, Message) error) error {
	for _, cursor := range []string{"0", ">"} {
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			reply, err := q.do("XREADGROUP", "GROUP", q.group, q.name,
				"COUNT", strconv.Itoa(drainBatch), "STREAMS", q.stream, cursor)
			if err != nil {
				return fmt.Errorf("queue: XREADGROUP: %w", err)
			}
			messages, err := parseStreamReply(reply)
			if err != nil {
				return err
			}
			if len(messages) == 0 {
				break
			}
			for _, m := range messages {
				if err := fn(ctx, m); err != nil {
					return err
				}
				if _, err := q.do("XACK", q.stream, q.group, m.ID); err != nil {
					return fmt.Errorf("queue: XACK %s: %w", m.ID, err)
				}
			}
			// The backlog cursor re-reads from 0 each time; without this the
			// loop would spin on entries it has just acknowledged.
			if cursor == "0" && len(messages) < drainBatch {
				break
			}
		}
	}
	return nil
}

// Close releases the connection.
func (q *RedisStream) Close() error { return q.conn.Close() }

// ---------------------------------------------------------------------------
// RESP
// ---------------------------------------------------------------------------

func (q *RedisStream) do(args ...string) (any, error) {
	_ = q.conn.SetDeadline(time.Now().Add(opTimeout))

	fmt.Fprintf(q.rw, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(q.rw, "$%d\r\n%s\r\n", len(a), a)
	}
	if err := q.rw.Flush(); err != nil {
		return nil, err
	}
	return readReply(q.rw.Reader)
}

// readReply decodes one RESP value. Bulk strings come back as string, arrays
// as []any, integers as int64, and a nil bulk or array as nil.
func readReply(r *bufio.Reader) (any, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return nil, errors.New("queue: empty reply from redis")
	}

	switch line[0] {
	case '+':
		return line[1:], nil
	case '-':
		return nil, errors.New(line[1:])
	case ':':
		return strconv.ParseInt(line[1:], 10, 64)
	case '$':
		n, err := strconv.Atoi(line[1:])
		if err != nil {
			return nil, err
		}
		if n < 0 {
			return nil, nil
		}
		buf := make([]byte, n+2) // payload plus CRLF
		if _, err := readFull(r, buf); err != nil {
			return nil, err
		}
		return string(buf[:n]), nil
	case '*':
		n, err := strconv.Atoi(line[1:])
		if err != nil {
			return nil, err
		}
		if n < 0 {
			return nil, nil
		}
		out := make([]any, n)
		for i := 0; i < n; i++ {
			if out[i], err = readReply(r); err != nil {
				return nil, err
			}
		}
		return out, nil
	default:
		return nil, fmt.Errorf("queue: unrecognised RESP prefix %q", line[0])
	}
}

func readFull(r *bufio.Reader, buf []byte) (int, error) {
	read := 0
	for read < len(buf) {
		n, err := r.Read(buf[read:])
		read += n
		if err != nil {
			return read, err
		}
	}
	return read, nil
}

// parseStreamReply flattens the XREADGROUP shape:
//
//	[ [ stream-name, [ [id, [k1, v1, k2, v2]], ... ] ], ... ]
func parseStreamReply(reply any) ([]Message, error) {
	if reply == nil {
		return nil, nil
	}
	streams, ok := reply.([]any)
	if !ok {
		return nil, fmt.Errorf("queue: unexpected XREADGROUP reply %T", reply)
	}

	var out []Message
	for _, s := range streams {
		pair, ok := s.([]any)
		if !ok || len(pair) != 2 {
			return nil, fmt.Errorf("queue: unexpected stream entry in XREADGROUP reply")
		}
		entries, ok := pair[1].([]any)
		if !ok {
			continue
		}
		for _, e := range entries {
			entry, ok := e.([]any)
			if !ok || len(entry) != 2 {
				return nil, fmt.Errorf("queue: unexpected entry shape in XREADGROUP reply")
			}
			id, _ := entry[0].(string)
			fields, _ := entry[1].([]any)
			m := Message{ID: id}
			for i := 0; i+1 < len(fields); i += 2 {
				k, _ := fields[i].(string)
				v, _ := fields[i+1].(string)
				switch k {
				case "key":
					m.Key = v
				case "body":
					m.Body = []byte(v)
				}
			}
			out = append(out, m)
		}
	}
	return out, nil
}
