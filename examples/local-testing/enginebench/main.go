// Command enginebench measures live totals, auto-numbers and batches on a
// NovaBase binary with a fresh data directory.
//
//	go run ./examples/local-testing/enginebench -bin ./novabase -features
//
// Without -features it only runs the plain batch scenario, which older binaries
// support too, so the same load can be compared before and after.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	bin      = flag.String("bin", "", "NovaBase binary")
	env      = flag.String("env", "", "extra server environment, K=V separated by ;")
	duration = flag.Duration("duration", 8*time.Second, "time per scenario")
	label    = flag.String("label", "run", "label printed with the results")
	features = flag.Bool("features", false, "also measure the new features")
)

var client = &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 600, MaxConnsPerHost: 0}}

var (
	base, token string
	stop        = func() {}
)

func call(method, path string, body any) (int, []byte, error) {
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, base+path, r)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	return res.StatusCode, b, err
}

func must(method, path string, body any) []byte {
	status, b, err := call(method, path, body)
	if err != nil || status >= 300 {
		stop()
		log.Fatalf("%s %s: %d %s %v", method, path, status, b, err)
	}
	return b
}

type result struct {
	n, errors int
	lat       []time.Duration
}

func load(workers int, op func(i int) bool) result {
	var (
		mu   sync.Mutex
		res  result
		next atomic.Int64
		wg   sync.WaitGroup
	)
	end := time.Now().Add(*duration)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var lat []time.Duration
			failed := 0
			for time.Now().Before(end) {
				start := time.Now()
				if op(int(next.Add(1))) {
					lat = append(lat, time.Since(start))
				} else {
					failed++
				}
			}
			mu.Lock()
			res.lat = append(res.lat, lat...)
			res.errors += failed
			mu.Unlock()
		}()
	}
	wg.Wait()
	res.n = len(res.lat)
	slices.Sort(res.lat)
	return res
}

func report(name string, r result) {
	p := func(q float64) float64 {
		if r.n == 0 {
			return 0
		}
		return float64(r.lat[int(q*float64(r.n-1))].Microseconds()) / 1000
	}
	fmt.Printf("%s | %-18s ok=%-6d err=%-3d req/s=%-7.0f p50=%.2fms p95=%.2fms p99=%.2fms\n",
		*label, name, r.n, r.errors, float64(r.n)/duration.Seconds(), p(.5), p(.95), p(.99))
}

func main() {
	flag.Parse()
	root, err := os.MkdirTemp("", "enginebench")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(root)
	dir := filepath.Join(root, "data")
	environ := append(os.Environ(), "NOVABASE_AGGREGATES=totals.amount")
	if *env != "" {
		environ = append(environ, strings.Split(*env, ";")...)
	}
	up := exec.Command(*bin, "superuser", "upsert", "bench@example.test", "bench-password-123", "--dir", dir)
	up.Env = environ
	if out, err := up.CombinedOutput(); err != nil {
		log.Fatal(string(out))
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	server := exec.Command(*bin, "serve", "--dir", dir, "--http", addr, "--hooksWatch=false", "--automigrate=false")
	server.Env = environ
	if err := server.Start(); err != nil {
		log.Fatal(err)
	}
	stop = func() { _ = server.Process.Kill(); _, _ = server.Process.Wait() }
	defer stop()
	base = "http://" + addr
	for range 200 {
		if status, _, err := call("GET", "/api/health", nil); err == nil && status == 200 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	var auth struct{ Token string }
	_ = json.Unmarshal(must("POST", "/api/collections/_superusers/auth-with-password", map[string]any{"identity": "bench@example.test", "password": "bench-password-123"}), &auth)
	token = auth.Token
	must("PATCH", "/api/settings", map[string]any{"batch": map[string]any{"enabled": true, "maxRequests": 50}})
	collection := func(name string, auto bool) {
		must("POST", "/api/collections", map[string]any{"name": name, "type": "base", "fields": []map[string]any{
			{"name": "number", "type": "number", "autoNumber": auto}, {"name": "amount", "type": "number"}}})
	}
	collection("plain", false)
	collection("totals", false)

	create := func(name string) func(int) bool {
		return func(i int) bool {
			status, _, err := call("POST", "/api/collections/"+name+"/records", map[string]any{"amount": i % 100})
			return err == nil && status == 200
		}
	}
	batch := func(extra map[string]any) func(int) bool {
		return func(i int) bool {
			var reqs []map[string]any
			for n := range 5 {
				r := map[string]any{"method": "POST", "url": "/api/collections/plain/records", "body": map[string]any{"amount": n}}
				if n > 0 {
					for k, v := range extra {
						r[k] = v
					}
				}
				reqs = append(reqs, r)
			}
			status, _, err := call("POST", "/api/batch", map[string]any{"requests": reqs})
			return err == nil && status == 200
		}
	}
	for _, c := range []int{1, 20} {
		report(fmt.Sprintf("batch5 c=%d", c), load(c, batch(nil)))
	}
	if !*features {
		return
	}
	for _, c := range []int{1, 20} {
		report(fmt.Sprintf("batch5 when c=%d", c), load(c, batch(map[string]any{"when": map[string]any{"ok": []int{0}}})))
		report(fmt.Sprintf("batch5 contin c=%d", c), load(c, batch(map[string]any{"onError": "continue"})))
	}
	collection("numbered", true)
	for _, c := range []int{1, 20} {
		report(fmt.Sprintf("plain num c=%d", c), load(c, create("plain")))
		report(fmt.Sprintf("auto num c=%d", c), load(c, create("numbered")))
	}
	var stats struct{ TotalItems int }
	var count struct{ TotalItems int }
	_ = json.Unmarshal(must("GET", "/api/collections/numbered/records?perPage=1", nil), &stats)
	_ = json.Unmarshal(must("GET", "/api/collections/numbered/records?perPage=1&filter=number%3E"+fmt.Sprint(stats.TotalItems), nil), &count)
	fmt.Printf("%s | auto numbers: %d rows, %d above the row count (0 means gapless)\n", *label, stats.TotalItems, count.TotalItems)

	// live totals over 10k rows
	for i := 0; i < 200; i++ {
		var reqs []map[string]any
		for range 50 {
			reqs = append(reqs, map[string]any{"method": "POST", "url": "/api/collections/totals/records", "body": map[string]any{"amount": 1}})
		}
		must("POST", "/api/batch", map[string]any{"requests": reqs})
	}
	report("create, 0 watchers", load(20, create("totals")))
	report("poll aggregate c=1", load(1, func(int) bool {
		status, _, err := call("GET", "/api/novabase/aggregates/totals?metrics=amount", nil)
		return err == nil && status == 200
	}))
	var pushes atomic.Int64
	counts := make(chan int, 100000)
	for n := range 100 {
		res, err := http.Get(base + "/api/realtime")
		if err != nil {
			log.Fatal(err)
		}
		r := bufio.NewReader(res.Body)
		var id string
		for id == "" {
			line, err := r.ReadString('\n')
			if err != nil {
				log.Fatal(err)
			}
			if rest, ok := strings.CutPrefix(line, "id:"); ok {
				id = strings.TrimSpace(rest)
			}
		}
		go func() {
			for {
				line, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if rest, ok := strings.CutPrefix(line, "data:"); ok {
					var v struct{ Count *int }
					if json.Unmarshal([]byte(rest), &v) == nil && v.Count != nil {
						pushes.Add(1)
						if n == 0 {
							counts <- *v.Count
						}
					}
				}
			}
		}()
		must("POST", "/api/realtime", map[string]any{"clientId": id, "subscriptions": []string{"novabase-totals/totals?metrics=amount"}})
	}
	current := <-counts
	time.Sleep(time.Second)
	for len(counts) > 0 {
		current = <-counts
	}
	var lat, writes []time.Duration
	for i := range 100 {
		start := time.Now()
		create("totals")(i)
		writes = append(writes, time.Since(start))
		current++
		deadline := time.After(5 * time.Second)
		for seen := false; !seen; {
			select {
			case got := <-counts:
				seen = got >= current
			case <-deadline:
				log.Fatal("push never arrived")
			}
		}
		lat = append(lat, time.Since(start))
		time.Sleep(150 * time.Millisecond)
	}
	slices.Sort(lat)
	slices.Sort(writes)
	fmt.Printf("%s | the write alone in that loop: p50=%.2fms p95=%.2fms\n", *label, float64(writes[50].Microseconds())/1000, float64(writes[95].Microseconds())/1000)
	fmt.Printf("%s | write->push, 100 watchers, 10k+ rows: p50=%.2fms p95=%.2fms\n", *label, float64(lat[50].Microseconds())/1000, float64(lat[95].Microseconds())/1000)
	before := pushes.Load()
	report("create, 100 watchers", load(20, create("totals")))
	time.Sleep(3 * time.Second)
	var final struct{ Count int }
	_ = json.Unmarshal(must("GET", "/api/novabase/aggregates/totals", nil), &final)
	last := current
	for len(counts) > 0 {
		last = <-counts
	}
	fmt.Printf("%s | burst: %d pushes to 100 watchers, last pushed count=%d, true count=%d\n", *label, pushes.Load()-before, last, final.Count)
}
