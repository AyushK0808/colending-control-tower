// Package doctor checks that the dependencies the current configuration claims
// to need are actually reachable.
//
// It exists so that a broken environment reports itself in one line rather than
// as a confusing failure three stages into a reconciliation run. Optional
// dependencies are reported as optional: a Redis or model backend that is
// switched off is a valid configuration, not a fault.
package doctor

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"colending/internal/config"
)

const dialTimeout = 5 * time.Second

// Check is the outcome of probing one dependency.
type Check struct {
	Name     string
	Required bool
	OK       bool
	Detail   string
	Err      error
}

// Report is the outcome of probing every configured dependency.
type Report struct {
	Checks []Check
}

// OK reports whether every *required* dependency is reachable. A failed
// optional check does not make the report unhealthy.
func (r Report) OK() bool {
	for _, c := range r.Checks {
		if c.Required && !c.OK {
			return false
		}
	}
	return true
}

func (r Report) String() string {
	var b strings.Builder
	for _, c := range r.Checks {
		mark := "ok  "
		switch {
		case c.OK:
		case c.Required:
			mark = "FAIL"
		default:
			mark = "warn"
		}
		fmt.Fprintf(&b, "[%s] %-10s %s\n", mark, c.Name, c.Detail)
		if c.Err != nil {
			fmt.Fprintf(&b, "            %v\n", c.Err)
		}
	}
	return b.String()
}

// Run probes every dependency the configuration selects.
func Run(ctx context.Context, env config.Env) Report {
	r := Report{Checks: []Check{checkPostgres(ctx, env.DatabaseURL)}}

	if env.RedisEnabled {
		r.Checks = append(r.Checks, checkRedis(ctx, env.RedisURL))
	} else {
		r.Checks = append(r.Checks, Check{
			Name:   "redis",
			OK:     true,
			Detail: "disabled (REDIS_ENABLED=false) — ingestion uses an in-process channel",
		})
	}

	r.Checks = append(r.Checks, checkAI(env))
	return r
}

// checkPostgres is the only required check. Everything financial lives here.
func checkPostgres(ctx context.Context, dsn string) Check {
	c := Check{Name: "postgres", Required: true}

	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		c.Err = err
		c.Detail = "unreachable — is `docker compose up -d` running, and does DATABASE_URL match POSTGRES_PORT?"
		return c
	}
	defer conn.Close(context.Background())

	var version string
	if err := conn.QueryRow(ctx, "select version()").Scan(&version); err != nil {
		c.Err = err
		c.Detail = "connected but not queryable"
		return c
	}

	c.OK = true
	c.Detail = firstFields(version, 2)
	return c
}

// checkRedis speaks the two lines of RESP needed to send PING, rather than
// taking a client dependency for a liveness probe.
func checkRedis(ctx context.Context, raw string) Check {
	c := Check{Name: "redis", Required: true}

	u, err := url.Parse(raw)
	if err != nil {
		c.Err = err
		c.Detail = "REDIS_URL is not a valid URL"
		return c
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
		c.Err = err
		c.Detail = "unreachable — set REDIS_ENABLED=false to use the in-process transport"
		return c
	}
	defer conn.Close()

	deadline, ok := dctx.Deadline()
	if ok {
		_ = conn.SetDeadline(deadline)
	}
	if _, err := conn.Write([]byte("PING\r\n")); err != nil {
		c.Err = err
		c.Detail = "connected but PING could not be sent"
		return c
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		c.Err = err
		c.Detail = "connected but PING was not answered"
		return c
	}
	if !strings.HasPrefix(line, "+PONG") {
		c.Err = fmt.Errorf("unexpected reply %q", strings.TrimSpace(line))
		c.Detail = "answered, but not as Redis"
		return c
	}

	c.OK = true
	c.Detail = "reachable at " + host
	return c
}

// checkAI reports configuration only. Reachability is probed by the assistance
// layer itself, which must degrade to a deterministic fallback rather than
// block a run — so an unreachable model is never a startup failure.
func checkAI(env config.Env) Check {
	c := Check{Name: "ai", OK: true}
	if !env.AIEnabled() {
		c.Detail = "disabled (AI_PROVIDER=null) — deterministic mode, full core available"
		return c
	}
	model := env.AIModel
	if model == "" {
		model = "(AI_MODEL unset)"
	}
	c.Detail = fmt.Sprintf("provider=%s model=%s — optional, read-only, deterministic fallback on failure",
		env.AIProvider, model)
	return c
}

func firstFields(s string, n int) string {
	f := strings.Fields(s)
	if len(f) > n {
		f = f[:n]
	}
	return strings.Join(f, " ")
}
