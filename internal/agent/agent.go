// Package agent runs inside the cluster, in a small helper pod. It sends requests to the service like users do,
// and at the same time it knocks on every pod directly to see if that pod answers.
//
// It talks to the command line program through its input and output, one JSON message per line.
package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Kinds of outcomes for a request. Everything except OK is a lost request.
const (
	OK          = "ok"
	Refused     = "refused"      // nobody listens at the address
	Unreachable = "unreachable"  // the address doesn't exist (any more)
	NoConnect   = "no-connect"   // no answer to the attempt to connect
	Cut         = "cut"          // the connection ended before the whole answer arrived
	CutIdle     = "cut-idle"     // the same, on a connection that had been used before and gave no byte of an answer
	TooSlow     = "too-slow"     // connected, but no whole answer in time
	ServerError = "server-error" // a 5xx answer, or another one than the one that was asked for
	Incomplete  = "incomplete"   // an answer that looks fine, but the text that has to be in it is missing
)

// Load says what to send.
type Load struct {
	Target  string            `json:"target"` // address and port of the service
	Host    string            `json:"host"`
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers,omitempty"`
	Data    string            `json:"data,omitempty"`    // the body of every request
	Expect  int               `json:"expect,omitempty"`  // the only status that is a good answer. 0 means everything below 500
	Contain string            `json:"contain,omitempty"` // a text that every good answer contains
	Check   string            `json:"check,omitempty"`   // the page that shows if a pod works, if the one above is slow or expensive
	Rate    int               `json:"rate"`              // requests a second
	Keep    int               `json:"keep"`              // connections that are kept open and used again, for half of the requests
	Timeout int               `json:"timeout"`           // milliseconds
}

// Command is a message to the agent.
type Command struct {
	Ping int               `json:"ping,omitempty"`
	Load *Load             `json:"load,omitempty"` // has to come before Pods and Go
	Go   bool              `json:"go,omitempty"`   // start sending requests
	Pods map[string]string `json:"pods,omitempty"` // name to address and port, always the whole list
	Stop bool              `json:"stop,omitempty"`
}

// Message is what the agent says. Times are microseconds on the agent's clock.
type Message struct {
	Pong    int      `json:"pong,omitempty"`
	At      int64    `json:"at,omitempty"`
	Request *Request `json:"req,omitempty"`
	Knock   *Knock   `json:"knock,omitempty"`
	Done    bool     `json:"done,omitempty"`
	Problem string   `json:"problem,omitempty"`
}

// Request is one request to the service.
type Request struct {
	At     int64  `json:"at"`
	Took   int64  `json:"took"`
	Kind   string `json:"kind"`
	Status int    `json:"status,omitempty"`
	Reused bool   `json:"reused,omitempty"` // it went over a connection that was already open
	Twice  bool   `json:"twice,omitempty"`  // that connection closed without an answer, so it was sent again over a new one
}

// forKnocks is what every pod is asked for directly, to see if it works.
func (l Load) forKnocks() Load {
	if l.Check != "" {
		l.Method, l.Path, l.Data, l.Contain = "GET", l.Check, "", ""
	}
	return l
}

// Knock says that a pod began or stopped answering. Serves is about whole, good answers, Listens about connections.
// Refuses means that the pod is there, but no program listens in it.
type Knock struct {
	Pod     string `json:"pod"`
	At      int64  `json:"at"`
	Listens bool   `json:"listens"`
	Serves  bool   `json:"serves"`
	Refuses bool   `json:"refuses,omitempty"`
}

const knockEvery = 20 * time.Millisecond

type agent struct {
	mu   sync.Mutex
	out  *bufio.Writer
	load Load
	wg   sync.WaitGroup

	podsMu sync.Mutex
	pods   map[string]context.CancelFunc
	port   atomic.Int64
	idle   chan *conn
}

func now() int64 { return time.Now().UnixMicro() }

func (l Load) good(status int) bool {
	if l.Expect != 0 {
		return status == l.Expect
	}
	return status < 500
}

// read reads a whole answer, and says if the text that has to be there is in it.
func (l Load) read(body io.Reader) (complete bool, err error) {
	if l.Contain == "" {
		_, err = io.Copy(io.Discard, body)
		return true, err
	}
	b, err := io.ReadAll(body)
	return bytes.Contains(b, []byte(l.Contain)), err
}

// ask writes a request to a connection.
func (l Load) ask(to io.Writer, connection string) error {
	host := l.Host
	var b strings.Builder
	for k, v := range l.Headers {
		if strings.EqualFold(k, "Host") {
			host = v
		} else {
			fmt.Fprintf(&b, "%s: %s\r\n", k, v)
		}
	}
	if l.Data != "" {
		fmt.Fprintf(&b, "Content-Length: %d\r\n", len(l.Data))
	}
	_, err := fmt.Fprintf(to, "%s %s HTTP/1.1\r\nHost: %s\r\nUser-Agent: drop-test\r\nConnection: %s\r\n%s\r\n%s", l.Method, l.Path, host, connection, b.String(), l.Data)
	return err
}

func (a *agent) say(m Message) {
	b, _ := json.Marshal(m)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.out.Write(b)
	a.out.WriteByte('\n')
	a.out.Flush()
}

// Run reads commands until it is told to stop or the input ends.
func Run(in io.Reader, out io.Writer) {
	a := &agent{out: bufio.NewWriter(out), pods: map[string]context.CancelFunc{}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lines := bufio.NewScanner(in)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var c Command
		if err := json.Unmarshal(lines.Bytes(), &c); err != nil {
			a.say(Message{Problem: "can't read a command: " + err.Error()})
			continue
		}
		switch {
		case c.Ping > 0:
			a.say(Message{Pong: c.Ping, At: now()})
		case c.Load != nil:
			a.load = *c.Load
		case c.Go:
			a.wg.Add(1)
			go func() { defer a.wg.Done(); a.send(ctx) }()
		case c.Pods != nil:
			a.knockOn(ctx, c.Pods)
		case c.Stop:
			cancel()
			a.wg.Wait()
			a.say(Message{Done: true, At: now()})
			return
		}
	}
}

// send starts requests at a steady pace, whether or not the ones before were answered. Users don't wait for each other.
func (a *agent) send(ctx context.Context) {
	a.idle = make(chan *conn, max(1, a.load.Keep))
	every := time.Second / time.Duration(a.load.Rate)
	next := time.Now()
	for i := 0; ctx.Err() == nil; i++ {
		time.Sleep(time.Until(next))
		next = next.Add(every)
		a.wg.Add(1)
		go func() {
			defer a.wg.Done()
			r := a.one(i%2 == 0 && a.load.Keep > 0)
			a.say(Message{Request: &r})
		}()
	}
}

type conn struct {
	net.Conn
	r *bufio.Reader
}

// one sends one request. With keep, it uses an open connection if there is one, and leaves it open afterwards.
//
// An open connection may close at the very moment when it's used again. Then nobody knows if the request arrived.
// HTTP allows to send it once more if that can't do harm (RFC 9110, 9.2.2), and browsers and many libraries do.
func (a *agent) one(keep bool) Request {
	began := time.Now()
	deadline := began.Add(time.Duration(a.load.Timeout) * time.Millisecond)
	r := a.try(keep, deadline)
	if r.Kind == CutIdle && harmless(a.load.Method) {
		again := a.try(false, deadline)
		again.At, again.Took, again.Reused, again.Twice = r.At, time.Since(began).Microseconds(), true, true
		return again
	}
	return r
}

func harmless(method string) bool {
	switch method {
	case "GET", "HEAD", "OPTIONS", "TRACE", "PUT", "DELETE":
		return true
	}
	return false
}

// open takes a connection that is still open and not in use. Browsers and libraries first look if the server has closed
// it in the meantime, so this does it too.
func (a *agent) open() *conn {
	for {
		select {
		case c := <-a.idle:
			c.SetReadDeadline(time.Now().Add(time.Millisecond))
			if _, err := c.r.Peek(1); errors.Is(err, os.ErrDeadlineExceeded) { // nothing to read, not even the end
				return c
			}
			c.Close()
		default:
			return nil
		}
	}
}

func (a *agent) try(keep bool, deadline time.Time) Request {
	l := a.load
	r := Request{At: now(), Kind: OK}
	began := time.Now()
	done := func(kind string) Request {
		r.Kind = kind
		r.Took = time.Since(began).Microseconds()
		return r
	}

	var c *conn
	if keep {
		c = a.open()
		r.Reused = c != nil
	}
	if c == nil {
		n, err := (&net.Dialer{Deadline: deadline}).Dial("tcp", l.Target)
		if err != nil {
			return done(connectProblem(err))
		}
		c = &conn{n, bufio.NewReader(n)}
	}
	c.SetDeadline(deadline)
	how := "close"
	if keep {
		how = "keep-alive"
	}
	if err := l.ask(c, how); err != nil {
		c.Close()
		return done(answerProblem(err, r.Reused, true))
	}
	if _, err := c.r.Peek(1); err != nil { // not one byte came back
		c.Close()
		return done(answerProblem(err, r.Reused, true))
	}
	res, err := http.ReadResponse(c.r, &http.Request{Method: l.Method})
	if err != nil {
		c.Close()
		return done(answerProblem(err, r.Reused, false))
	}
	complete, err := l.read(res.Body)
	r.Status = res.StatusCode
	if err != nil {
		c.Close()
		return done(answerProblem(err, r.Reused, false))
	}
	kept := false
	if keep && !res.Close {
		c.SetDeadline(time.Time{})
		select {
		case a.idle <- c:
			kept = true
		default:
		}
	}
	if !kept {
		c.Close()
	}
	if !l.good(res.StatusCode) {
		return done(ServerError)
	}
	if !complete {
		return done(Incomplete)
	}
	return done(OK)
}

func connectProblem(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return Refused
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return Unreachable
	case errors.As(err, &ne) && ne.Timeout():
		return NoConnect
	}
	return Cut
}

func answerProblem(err error, reused, nothing bool) string {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() || errors.Is(err, os.ErrDeadlineExceeded) {
		return TooSlow
	}
	if reused && nothing {
		return CutIdle
	}
	return Cut
}

// knockOn keeps one knocker for each pod in the list.
func (a *agent) knockOn(ctx context.Context, pods map[string]string) {
	a.podsMu.Lock()
	defer a.podsMu.Unlock()
	for name, stop := range a.pods {
		if _, ok := pods[name]; !ok {
			stop()
			delete(a.pods, name)
		}
	}
	for name, addr := range pods {
		if a.pods[name] == nil {
			podCtx, stop := context.WithCancel(ctx)
			a.pods[name] = stop
			a.wg.Add(1)
			go func() { defer a.wg.Done(); a.knock(podCtx, name, addr) }()
		}
	}
}

// knock connects to one pod again and again, and reports each time its answer changes. Connecting is cheap, so it's done
// often. A real page is asked for less often, on the side, because it can be slow.
//
// Knocks have their own range of local ports, below the one that normal connections use. Otherwise a knock and a request
// sometimes get the same port, and the kernel, which has to translate the service's address, mixes the two up.
func (a *agent) knock(ctx context.Context, name, addr string) {
	var mu sync.Mutex
	var last *Knock
	var listens, serves, refuses bool
	report := func(at int64) { // with mu held
		if last == nil || last.Listens != listens || last.Serves != serves || last.Refuses != refuses {
			last = &Knock{Pod: name, At: at, Listens: listens, Serves: serves, Refuses: refuses}
			k := *last
			a.say(Message{Knock: &k})
		}
	}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		for ctx.Err() == nil {
			at := now()
			ok := false
			if c, err := a.connect(addr); err == nil {
				ok = ask(c, a.load.forKnocks())
			}
			mu.Lock()
			serves = ok
			report(at)
			mu.Unlock()
			if ok { // it's known to work, so don't keep it busy. If it stops listening, the other loop sees that
				time.Sleep(25 * knockEvery)
			} else {
				time.Sleep(5 * knockEvery)
			}
		}
	}()
	for next := time.Now(); ctx.Err() == nil; {
		at := now()
		c, err := a.connect(addr)
		if err == nil {
			c.Close()
		}
		mu.Lock()
		if listens = err == nil; !listens {
			serves = false
		}
		refuses = errors.Is(err, syscall.ECONNREFUSED)
		report(at)
		mu.Unlock()
		if next = next.Add(knockEvery); time.Until(next) < 0 {
			next = time.Now()
		}
		time.Sleep(time.Until(next))
	}
}

const firstPort, lastPort = 10000, 32000

func (a *agent) connect(addr string) (net.Conn, error) {
	for tries := 0; ; tries++ {
		port := firstPort + int(a.port.Add(1))%(lastPort-firstPort)
		c, err := (&net.Dialer{Timeout: 200 * time.Millisecond, LocalAddr: &net.TCPAddr{Port: port}}).Dial("tcp", addr)
		if errors.Is(err, syscall.EADDRINUSE) && tries < 100 {
			continue
		}
		if err == nil {
			c.(*net.TCPConn).SetLinger(0) // leave nothing behind in the kernel's tables
		}
		return c, err
	}
}

func ask(c net.Conn, l Load) bool {
	defer c.Close()
	c.SetDeadline(time.Now().Add(time.Duration(l.Timeout) * time.Millisecond))
	l.ask(c, "close")
	res, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: l.Method})
	if err != nil {
		return false
	}
	complete, err := l.read(res.Body)
	return err == nil && complete && l.good(res.StatusCode)
}
