package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/steviebps/realm/cmd"
)

// statsEnv, when set, makes this program run as realm, serving its stats on
// the address it holds (see serve).
const statsEnv = "STREAMLOAD_STATS_ADDR"

// stats is what the server reports of itself.
type stats struct {
	HeapAlloc  uint64 `json:"heapAlloc"`
	StackInuse uint64 `json:"stackInuse"`
	Goroutines int    `json:"goroutines"`
	// RSS is the resident set size (see serve); MaxRSS its peak since the
	// process started.
	RSS    uint64 `json:"rss"`
	MaxRSS uint64 `json:"maxRSS"`
	// CPU is the user and system CPU time the server has used.
	CPU time.Duration `json:"cpu"`
}

// serve runs realm (as main.go does, with this program's arguments) and, on
// addr, GET /stats and Go's profiles under /debug/pprof/. /stats?gc=1
// collects garbage and returns freed memory to the OS first, so the memory
// it reports is what the server holds, and reports RSS, which /stats leaves
// out: reading it runs ps, whose start would count in the CPU time measured
// between two calls.
func serve(addr string) {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/stats", func(w http.ResponseWriter, r *http.Request) {
		gc := r.URL.Query().Get("gc") != ""
		if gc {
			debug.FreeOSMemory()
		}
		s, err := readStats(gc)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s)
	})
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "streamload:", err)
		os.Exit(1)
	}
	go func() { _ = http.Serve(ln, mux) }()
	cmd.Execute()
}

// readStats reports the process's memory and CPU time, and its RSS when rss
// is set.
func readStats(rss bool) (stats, error) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	s := stats{HeapAlloc: m.HeapAlloc, StackInuse: m.StackInuse, Goroutines: runtime.NumGoroutine()}
	s.CPU, s.MaxRSS = cpuTime()
	if !rss {
		return s, nil
	}
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		return stats{}, fmt.Errorf("ps: %w", err)
	}
	kib, err := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		return stats{}, fmt.Errorf("ps: %w", err)
	}
	s.RSS = kib << 10
	return s, nil
}

// server is a realm server this program started (see startServer).
type server struct {
	addr, statsAddr string
	dir             string
	proc            *exec.Cmd
	log             *os.File
}

// startServer starts this program as a realm server with bigcache storage,
// as --dev has, holding at most maxStreams streams, and waits for it to be
// ready. Its log goes to a file in a directory of its own.
func startServer(ctx context.Context, maxStreams int) (*server, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	ports, err := freePorts(2)
	if err != nil {
		return nil, err
	}
	port, statsPort := ports[0], ports[1]
	dir, err := os.MkdirTemp("", "streamload-")
	if err != nil {
		return nil, err
	}
	started := false
	defer func() {
		if !started {
			_ = os.RemoveAll(dir)
		}
	}()
	config, err := json.Marshal(map[string]any{"server": map[string]any{
		"storage":     "bigcache",
		"options":     map[string]string{},
		"port":        strconv.Itoa(port),
		"inheritable": true,
		"maxStreams":  maxStreams,
		"logLevel":    "warn",
	}})
	if err != nil {
		return nil, err
	}
	configPath := filepath.Join(dir, "realm.json")
	if err := os.WriteFile(configPath, config, 0o600); err != nil {
		return nil, err
	}
	log, err := os.Create(filepath.Join(dir, "server.log"))
	if err != nil {
		return nil, err
	}
	s := &server{
		addr:      "127.0.0.1:" + strconv.Itoa(port),
		statsAddr: "127.0.0.1:" + strconv.Itoa(statsPort),
		dir:       dir,
		log:       log,
	}
	s.proc = exec.Command(exe, "server", "--config", configPath)
	s.proc.Env = append(os.Environ(), statsEnv+"="+s.statsAddr)
	s.proc.Stdout, s.proc.Stderr = log, log
	if err := s.proc.Start(); err != nil {
		_ = log.Close()
		return nil, err
	}
	started = true
	if err := s.waitReady(ctx); err != nil {
		logged, _ := os.ReadFile(log.Name())
		s.stop()
		return nil, fmt.Errorf("%w; its log:\n%s", err, logged)
	}
	return s, nil
}

// waitReady waits until the server answers /readyz and /stats.
func (s *server) waitReady(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for _, u := range []string{"http://" + s.addr + "/readyz", "http://" + s.statsAddr + "/stats"} {
		for {
			if err := get(ctx, u, nil); err == nil {
				break
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("the server did not start: %w", ctx.Err())
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	return nil
}

// stats returns what the server reports of itself; with gc, after it has
// collected garbage and returned freed memory to the OS.
func (s *server) stats(ctx context.Context, gc bool) (stats, error) {
	u := "http://" + s.statsAddr + "/stats"
	if gc {
		u += "?gc=1"
	}
	var st stats
	err := get(ctx, u, &st)
	return st, err
}

// stop kills the server, which closes its streams before the client does,
// so the closed connections linger on the server's port rather than taking
// the client's ephemeral ports from the next run.
func (s *server) stop() {
	_ = s.proc.Process.Kill()
	_ = s.proc.Wait()
	_ = s.log.Close()
	_ = os.RemoveAll(s.dir)
}

// put writes body to the chamber at path (POST, which stores it whole).
func (s *server) put(ctx context.Context, path string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+s.addr+"/v1/chambers"+path, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("POST %s: %s: %s", path, resp.Status, msg)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

// get fetches u, decoding its JSON into v unless v is nil.
func get(ctx context.Context, u string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", u, resp.Status)
	}
	if v == nil {
		_, err = io.Copy(io.Discard, resp.Body)
		return err
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

// freePorts returns n distinct ports nothing listens on, so each run's
// server has its own.
func freePorts(n int) ([]int, error) {
	var ports []int
	for range n {
		ln, err := net.Listen("tcp", ":0")
		if err != nil {
			return nil, err
		}
		// held until all are chosen, so none is chosen twice
		defer ln.Close()
		ports = append(ports, ln.Addr().(*net.TCPAddr).Port)
	}
	return ports, nil
}
