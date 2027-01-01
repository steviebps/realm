//go:build unix

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	mathrand "math/rand/v2"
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
	"syscall"
	"time"

	"github.com/steviebps/realm/cmd"
)

// serveEnv, when set, makes this program the server of a load test, which
// reports what it uses at the address the variable holds.
const serveEnv = "REALM_CAPACITY_SERVE"

// usage is what the server's process uses, in bytes and seconds.
type usage struct {
	Heap    float64
	Stacks  float64
	CPU     float64
	PeakRSS float64
	// RSS is measured from outside the process, by server.usage.
	RSS float64
}

// serve runs the realm CLI on this process's arguments, and reports what the
// process uses on a listener of its own.
func serve() {
	mux := http.NewServeMux()
	mux.HandleFunc("/usage", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("settled") != "" {
			// A collection at most halves a stack, so a few are needed to
			// bring the streams' to the size they stay at.
			for range 4 {
				runtime.GC()
			}
			debug.FreeOSMemory()
		}
		_ = json.NewEncoder(w).Encode(ownUsage())
	})
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	go func() {
		fmt.Fprintln(os.Stderr, http.ListenAndServe(os.Getenv(serveEnv), mux))
		os.Exit(1)
	}()
	cmd.Execute()
}

// ownUsage returns what this process uses, without its RSS.
func ownUsage() usage {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	var ru syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru) // fails only on a bad argument
	return usage{
		Heap:    float64(mem.HeapAlloc),
		Stacks:  float64(mem.StackInuse),
		CPU:     time.Duration(ru.Utime.Nano() + ru.Stime.Nano()).Seconds(),
		PeakRSS: peakRSS(ru),
	}
}

// peakRSS returns the most memory this process has held, of which ru is the
// usage.
func peakRSS(ru syscall.Rusage) float64 {
	// Linux starts ru.Maxrss at the peak of the process that started this
	// one, which is the load test's, but VmHWM at zero.
	status, _ := os.ReadFile("/proc/self/status") // there is none on macOS
	for line := range strings.Lines(string(status)) {
		var kib float64
		if n, _ := fmt.Sscanf(line, "VmHWM: %f kB", &kib); n == 1 {
			return kib * 1024
		}
	}
	if runtime.GOOS == "darwin" {
		return float64(ru.Maxrss) // in bytes, on macOS alone
	}
	return float64(ru.Maxrss) * 1024
}

// server is a realm server under test, in a process of its own.
type server struct {
	// address is where it serves the API, and control where it reports what
	// it uses.
	address, control string
	// roots holds the certificate it serves TLS with; nil when it does not.
	roots *x509.CertPool
	// proc is nil until the server starts, and exited is closed once it exits.
	proc   *exec.Cmd
	exited chan struct{}
	dir    string
}

// startServer starts a server that holds at least streams streams of either
// kind, and waits until it answers. The caller stops it.
func startServer(ctx context.Context, streams int, tls bool) (*server, error) {
	addresses, err := freeAddresses(2)
	if err != nil {
		return nil, err
	}
	s := &server{address: addresses[0], control: addresses[1]}
	if s.dir, err = os.MkdirTemp("", "realm-capacity-"); err != nil {
		return nil, err
	}
	if err := s.start(ctx, streams, tls); err != nil {
		s.stop()
		return nil, err
	}
	return s, nil
}

func (s *server) start(ctx context.Context, streams int, tls bool) error {
	_, port, _ := net.SplitHostPort(s.address) // freeAddresses' have one
	config := cmd.NewDefaultServerConfig()
	config.Server.Port = port
	// evaluation streams may take three quarters of them
	config.Server.MaxStreams = 2 * streams
	config.Server.LogLevel = "error"
	if tls {
		if err := s.makeCertificate(&config.Server); err != nil {
			return err
		}
	}
	data, err := json.Marshal(config)
	if err != nil {
		return err
	}
	configFile := filepath.Join(s.dir, "realm.json")
	if err := os.WriteFile(configFile, data, 0o600); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	proc := exec.Command(self, "server", "--config", configFile)
	proc.Env = append(os.Environ(), serveEnv+"="+s.control)
	proc.Stderr = os.Stderr
	if err := proc.Start(); err != nil {
		return err
	}
	s.proc, s.exited = proc, make(chan struct{})
	go func() {
		_ = proc.Wait() // stop kills it, and its own log says why it fails
		close(s.exited)
	}()
	return s.waitReady(ctx)
}

// freeAddresses returns n loopback addresses nothing listens on. Their ports
// are below those a system hands out to whoever asks for any, so another
// process is unlikely to take one before the server does.
func freeAddresses(n int) ([]string, error) {
	var addresses []string
	for range 100 {
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", 10_000+mathrand.N(20_000)))
		if err != nil {
			continue // most likely taken
		}
		defer l.Close() // once all are found, so that they differ
		if addresses = append(addresses, l.Addr().String()); len(addresses) == n {
			return addresses, nil
		}
	}
	return nil, errors.New("found no free port")
}

// makeCertificate has the server serve TLS with a new certificate, which
// s.roots trusts.
func (s *server) makeCertificate(config *cmd.ServerConfig) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "realm capacity"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return err
	}
	s.roots = x509.NewCertPool()
	s.roots.AddCert(cert)
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	config.CertFile, config.KeyFile = filepath.Join(s.dir, "cert.pem"), filepath.Join(s.dir, "key.pem")
	return errors.Join(
		os.WriteFile(config.CertFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600),
		os.WriteFile(config.KeyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600),
	)
}

// waitReady waits until both of the server's listeners accept connections.
func (s *server) waitReady(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for _, address := range []string{s.control, s.address} {
		for {
			conn, err := net.Dial("tcp", address)
			if err == nil {
				conn.Close()
				break
			}
			select {
			case <-s.exited:
				return errors.New("the server exited as it started")
			case <-ctx.Done():
				return fmt.Errorf("the server did not start: %w", err)
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	return nil
}

// stop kills the server and removes its files. Its streams' connections break.
func (s *server) stop() {
	if s.proc != nil {
		_ = s.proc.Process.Kill() // it may have exited already
		<-s.exited
	}
	_ = os.RemoveAll(s.dir) // what is left is the OS's to clean up
}

// usage returns what the server uses now or, when settled is set, once it
// has collected its garbage and given back the memory it does not need.
func (s *server) usage(ctx context.Context, settled bool) (usage, error) {
	path := "/usage"
	if settled {
		path += "?settled=1"
	}
	data, err := s.get(ctx, path)
	if err != nil {
		return usage{}, err
	}
	var u usage
	if err := json.Unmarshal(data, &u); err != nil {
		return usage{}, err
	}
	out, err := exec.CommandContext(ctx, "ps", "-o", "rss=", "-p", strconv.Itoa(s.proc.Process.Pid)).Output()
	if err != nil {
		return usage{}, fmt.Errorf("ps: %w", err)
	}
	rss, err := strconv.ParseFloat(string(bytes.TrimSpace(out)), 64)
	if err != nil {
		return usage{}, fmt.Errorf("ps: %w", err)
	}
	u.RSS = rss * 1024
	return u, nil
}

// profile writes the server's profile at path (of net/http/pprof) to file.
func (s *server) profile(ctx context.Context, path, file string) error {
	data, err := s.get(ctx, "/debug/pprof/"+path)
	if err != nil {
		return err
	}
	return os.WriteFile(file, data, 0o600)
}

// get reads path from the server's control listener.
func (s *server) get(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+s.control+path, nil)
	if err != nil {
		return nil, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err == nil && res.StatusCode != http.StatusOK {
		err = fmt.Errorf("%s: %s: %s", path, res.Status, data)
	}
	return data, err
}
