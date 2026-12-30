package agent

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// server answers each connection with fn, which gets the connection after the request was read.
func server(t *testing.T, fn func(c net.Conn, n int64)) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	var n atomic.Int64
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				r := bufio.NewReader(c)
				for {
					if _, err := http.ReadRequest(r); err != nil {
						return
					}
					fn(c, n.Add(1))
				}
			}()
		}
	}()
	return l.Addr().String()
}

const fine = "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"

func TestHowRequestsEnd(t *testing.T) {
	nobody, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := nobody.Addr().String()
	nobody.Close()
	for want, target := range map[string]string{
		OK:      server(t, func(c net.Conn, _ int64) { io.WriteString(c, fine) }),
		Refused: closed,
		Cut: server(t, func(c net.Conn, _ int64) {
			io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nhalf")
			c.Close()
		}),
		TooSlow:     server(t, func(net.Conn, int64) { time.Sleep(time.Second) }),
		ServerError: server(t, func(c net.Conn, _ int64) { io.WriteString(c, "HTTP/1.1 503 No\r\nContent-Length: 0\r\n\r\n") }),
		Incomplete:  server(t, func(c net.Conn, _ int64) { io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nok, a") }),
	} {
		a := &agent{load: Load{Target: target, Method: "GET", Path: "/", Timeout: 300}, idle: make(chan *conn, 1)}
		if want == Incomplete {
			a.load.Contain = "and the end"
		}
		if r := a.one(false); r.Kind != want {
			t.Errorf("%s, not %s", r.Kind, want)
		}
	}
}

// Users and knocks have to ask for the same thing, and agree on what a good answer is.
func TestWhatIsSent(t *testing.T) {
	var asked []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		asked = append(asked, strings.Join([]string{r.Method, r.Host, r.URL.Path, r.Header.Get("Content-Type"), string(body)}, " "))
		w.WriteHeader(http.StatusNotFound)
	}))
	defer s.Close()
	l := Load{Target: strings.TrimPrefix(s.URL, "http://"), Host: "shop", Method: "POST", Path: "/buy", Data: `{"n":1}`, Timeout: 1000,
		Headers: map[string]string{"host": "shop.example", "Content-Type": "application/json"}}
	for expect, want := range map[int]bool{0: true, 404: true, 200: false} {
		asked = nil
		l.Expect = expect
		a := &agent{load: l, idle: make(chan *conn, 1)}
		if r := a.one(false); (r.Kind == OK) != want || r.Status != 404 {
			t.Errorf("expect %d: %+v", expect, r)
		}
		c, err := net.Dial("tcp", l.Target)
		if err != nil {
			t.Fatal(err)
		}
		if ask(c, l) != want {
			t.Errorf("expect %d: the knock disagrees", expect)
		}
		if one := `POST shop.example /buy application/json {"n":1}`; len(asked) != 2 || asked[0] != one || asked[1] != one {
			t.Errorf("asked %q", asked)
		}
	}
}

// Knocks come often, so they can ask for something cheaper.
func TestKnocksCanAskForAnotherPage(t *testing.T) {
	l := Load{Method: "POST", Path: "/buy", Data: "x", Contain: "bought", Expect: 200}
	if k := l.forKnocks(); k.Method != "POST" || k.Path != "/buy" || k.Data != "x" || k.Contain != "bought" {
		t.Errorf("without another page: %+v", k)
	}
	l.Check = "/alive"
	if k := l.forKnocks(); k.Method != "GET" || k.Path != "/alive" || k.Data != "" || k.Contain != "" || k.Expect != 200 {
		t.Errorf("%+v", k)
	}
}

// An open connection that closes is tried once more for a GET. For a POST that could order something twice.
func TestAnOpenConnectionThatCloses(t *testing.T) {
	for method, want := range map[string]Request{"GET": {Kind: OK, Twice: true, Reused: true}, "POST": {Kind: CutIdle, Reused: true}} {
		target := server(t, func(c net.Conn, n int64) {
			if n == 2 { // the second request on the first connection
				c.Close()
				return
			}
			io.WriteString(c, fine)
		})
		a := &agent{load: Load{Target: target, Method: method, Path: "/", Timeout: 1000}, idle: make(chan *conn, 1)}
		if r := a.one(true); r.Kind != OK || r.Reused {
			t.Fatalf("the first one: %+v", r)
		}
		if r := a.one(true); r.Kind != want.Kind || r.Twice != want.Twice || r.Reused != want.Reused {
			t.Errorf("%s: %+v", method, r)
		}
	}
}

// If the server has closed an open connection some time ago, everybody sees that and opens a new one. Nothing is lost.
func TestAConnectionThatWasClosedBefore(t *testing.T) {
	target := server(t, func(c net.Conn, n int64) {
		io.WriteString(c, fine)
		if n == 1 {
			c.Close()
		}
	})
	a := &agent{load: Load{Target: target, Method: "POST", Path: "/", Timeout: 1000}, idle: make(chan *conn, 1)}
	a.one(true)
	time.Sleep(50 * time.Millisecond)
	if r := a.one(true); r.Kind != OK || r.Reused || r.Twice {
		t.Errorf("%+v", r)
	}
	if r := a.one(true); r.Kind != OK || !r.Reused {
		t.Errorf("one that is still open has to be used: %+v", r)
	}
}

// The whole agent, spoken to like from the command line: it knocks, it sends, it notices a pod that stops.
func TestRun(t *testing.T) {
	var ready atomic.Bool
	pod := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	addr := strings.TrimPrefix(pod.URL, "http://")
	in, commands := io.Pipe()
	messages, out := io.Pipe()
	go func() { Run(in, out); out.Close() }()
	say := json.NewEncoder(commands)
	heard := json.NewDecoder(messages)
	next := func() (m Message) {
		t.Helper()
		if err := heard.Decode(&m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	say.Encode(Command{Ping: 7})
	if m := next(); m.Pong != 7 || time.Since(time.UnixMicro(m.At)).Abs() > time.Second {
		t.Fatal(m)
	}
	say.Encode(Command{Load: &Load{Target: addr, Method: "GET", Path: "/", Rate: 200, Keep: 2, Timeout: 1000}})
	say.Encode(Command{Pods: map[string]string{"a": addr}})
	knock := func(ok func(k Knock) bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
			if m := next(); m.Knock != nil && ok(*m.Knock) {
				return
			}
		}
		t.Fatal("that didn't happen")
	}
	knock(func(k Knock) bool { return k.Listens && !k.Serves }) // it listens, but isn't ready
	ready.Store(true)
	knock(func(k Knock) bool { return k.Serves })
	say.Encode(Command{Go: true})
	good := 0
	for good < 40 {
		if m := next(); m.Request != nil && m.Request.Kind == OK {
			good++
		}
	}
	pod.CloseClientConnections()
	pod.Close()
	knock(func(k Knock) bool { return !k.Listens && !k.Serves })
	go say.Encode(Command{Stop: true})
	for !next().Done {
	}
}
