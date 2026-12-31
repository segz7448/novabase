// Command turbobench is the Turbo Engine X100 load check. It starts a NovaBase
// binary on a fresh data directory, drives the record API and prints measured
// throughput and latency.
//
//	go run ./examples/local-testing/turbobench -bin ./novabase [-duration 8s] [-env K=V;K2=V2]
package main

import (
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
	bin           = flag.String("bin", "", "NovaBase binary")
	env           = flag.String("env", "", "extra server environment, K=V separated by ;")
	duration      = flag.Duration("duration", 8*time.Second, "time per scenario")
	label         = flag.String("label", "run", "label printed with the results")
	readP95Budget = flag.Duration("read-p95-budget", 0, "optional maximum HTTP mixed-read p95, including pool and server time")
	workloads     = flag.String("workloads", "all", "comma-separated workloads: all, c100, mixed, stress")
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
	if method == "GET" && strings.Contains(path, "_nb_bench_uncached=1") {
		req.Header.Set("Cache-Control", "no-cache")
	}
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
	elapsed   time.Duration
}

func load(workers int, op func(i int) bool) result {
	var (
		mu   sync.Mutex
		res  result
		next atomic.Int64
		wg   sync.WaitGroup
	)
	began := time.Now()
	end := began.Add(*duration)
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
	res.elapsed = time.Since(began)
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
	fmt.Printf("%s | %-18s ok=%-6d err=%-3d s=%.3f req/s=%-7.0f p50=%.2fms p95=%.2fms p99=%.2fms\n",
		*label, name, r.n, r.errors, r.elapsed.Seconds(), float64(r.n)/r.elapsed.Seconds(), p(.5), p(.95), p(.99))
}

func record(i int) map[string]any {
	return map[string]any{"title": fmt.Sprintf("order %d quick brown fox", i), "body": strings.Repeat("lorem ipsum dolor sit amet ", 8), "qty": i % 100}
}

func main() {
	flag.Parse()
	selected := map[string]bool{}
	for _, w := range strings.Split(*workloads, ",") {
		if w != "all" && w != "c100" && w != "mixed" && w != "stress" {
			log.Fatalf("unknown workload %q", w)
		}
		selected[w] = true
	}
	root, err := os.MkdirTemp("", "turbobench")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(root)
	// everything the server writes, migrations included, stays inside root
	dir := filepath.Join(root, "data")
	environ := os.Environ()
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
	must("POST", "/api/collections", map[string]any{"name": "bench", "type": "base", "fields": []map[string]any{
		{"name": "title", "type": "text"}, {"name": "body", "type": "text"}, {"name": "qty", "type": "number"}}})

	var ids []string
	for i := range 500 {
		var r struct{ Id string }
		_ = json.Unmarshal(must("POST", "/api/collections/bench/records", record(i)), &r)
		ids = append(ids, r.Id)
	}

	create := func(i int) bool {
		status, _, err := call("POST", "/api/collections/bench/records", record(i))
		return err == nil && status == 200
	}
	update := func(i int) bool {
		status, _, err := call("PATCH", "/api/collections/bench/records/"+ids[i%len(ids)], map[string]any{"qty": i})
		return err == nil && status == 200
	}
	read := func(i int) bool {
		status, _, err := call("GET", "/api/collections/bench/records/"+ids[i%len(ids)], nil)
		return err == nil && status == 200
	}
	if selected["stress"] {
		uncachedRead := func(i int) bool {
			status, _, err := call("GET", "/api/collections/bench/records/"+ids[i%len(ids)]+"?_nb_bench_uncached=1", nil)
			return err == nil && status == 200
		}
		// This check is about acknowledged writes, not physical parallel commits.
		// Count committed rows in a fresh database after each closed-loop run.
		checkCount := func(want int) {
			var page struct{ TotalItems int }
			body := must("GET", "/api/collections/bench/records?perPage=1&_nb_bench_uncached=1", nil)
			if err := json.Unmarshal(body, &page); err != nil || page.TotalItems != want {
				stop()
				_ = os.RemoveAll(root)
				log.Fatalf("acknowledged row count: got %d, want %d: %v", page.TotalItems, want, err)
			}
		}
		count := len(ids)
		failed := false
		for _, c := range []int{64, 256} {
			writes := load(c, create)
			report(fmt.Sprintf("stress create c=%d", c), writes)
			count += writes.n
			checkCount(count)
			failed = failed || writes.errors != 0 || writes.n == 0
		}
		var reads, writes result
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); reads = load(64, uncachedRead) }()
		go func() { defer wg.Done(); writes = load(64, create) }()
		wg.Wait()
		report("stress mixed reads c=64", reads)
		report("stress mixed writes c=64", writes)
		count += writes.n
		checkCount(count)
		fmt.Printf("%s | stress exact row count: %d (including %d seed rows)\n", *label, count, len(ids))
		if failed || reads.errors != 0 || reads.n == 0 || writes.errors != 0 || writes.n == 0 {
			stop()
			_ = os.RemoveAll(root)
			log.Fatal("stress workload had failed or missing requests")
		}
	}
	for _, c := range []int{1, 20, 100} {
		if !selected["all"] && (c != 100 || !selected["c100"]) {
			continue
		}
		report(fmt.Sprintf("create c=%d", c), load(c, create))
	}
	if selected["all"] {
		report("update c=20", load(20, update))
	}
	if !selected["all"] && !selected["mixed"] {
		return
	}
	// reads while 20 writers are busy
	var reads, writes result
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); reads = load(20, read) }()
	go func() { defer wg.Done(); writes = load(20, create) }()
	wg.Wait()
	report("mixed reads c=20", reads)
	report("mixed writes c=20", writes)
	if *readP95Budget > 0 {
		if reads.errors != 0 || reads.n == 0 || reads.lat[(reads.n-1)*95/100] > *readP95Budget {
			// Exit only after stopping the child and removing ephemeral state.
			stop()
			_ = os.RemoveAll(root)
			log.Fatalf("mixed-read p95 budget not met: %s", *readP95Budget)
		}
	}
}
