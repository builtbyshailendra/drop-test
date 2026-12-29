// Shop is a small web shop with bad habits that can be switched on, to test Drop Test with.
package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

func seconds(name string, otherwise float64) time.Duration {
	if f, err := strconv.ParseFloat(os.Getenv(name), 64); err == nil {
		otherwise = f
	}
	return time.Duration(otherwise * float64(time.Second))
}

func main() {
	start := seconds("START", 0)     // before it listens
	warmup := seconds("WARMUP", 0)   // after that, before pages work
	work := seconds("WORK", 0.02)    // for one page
	long := seconds("LONG", 0)       // one page in twenty takes this long
	errors := seconds("ERRORS", 0)   // share of pages that always fail
	atOnce := seconds("AT_ONCE", 0)  // pages that can be made at the same time. 0 means no limit
	atEnd := os.Getenv("ON_SIGTERM") // "finish" (the default), "die" or "ignore"

	var ready atomic.Bool
	time.Sleep(start)
	time.AfterFunc(warmup, func() { ready.Store(true) })
	var busy chan struct{}
	if n := int(atOnce.Seconds()); n > 0 {
		busy = make(chan struct{}, n)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /alive", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "yes") }) // always
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if !ready.Load() || rand.Float64() < errors.Seconds() {
			http.Error(w, "something went wrong", http.StatusInternalServerError)
			return
		}
		if busy != nil {
			busy <- struct{}{}
			defer func() { <-busy }()
		}
		if d := work; long > 0 && rand.IntN(20) == 0 {
			time.Sleep(long)
		} else {
			time.Sleep(d)
		}
		fmt.Fprintln(w, "a page from", os.Getenv("HOSTNAME"))
	})
	server := &http.Server{Addr: ":8080", Handler: mux}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	var done sync.WaitGroup
	done.Add(1)
	go func() {
		defer done.Done()
		<-stop
		switch atEnd {
		case "die":
			os.Exit(0)
		case "ignore":
			select {}
		default:
			server.Shutdown(context.Background())
		}
	}()
	if err := server.ListenAndServe(); err != http.ErrServerClosed {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	done.Wait()
}
