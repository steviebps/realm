package cmd

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log" //nolint:depguard // http.Server.ErrorLog takes a *log.Logger: serverErrorLog makes one that writes to the structured log
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
	"github.com/steviebps/realm/helper/logging"
	realmhttp "github.com/steviebps/realm/http"
	storage "github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/webhooks"
	"golang.org/x/mod/semver"
)

var serverCmd = &cobra.Command{
	Use:   "server",
	Short: "Starts realm server",
	Long:  "Starts realm server",
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		if err := runServer(cmd); err != nil {
			// Logged here rather than printed by cobra, so startup failures
			// stay in the server's structured log.
			logging.Ctx(ctx).ErrorCtx(ctx).Msg(err.Error())
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			return err
		}
		return nil
	},
}

// runServer serves until a shutdown signal, returning startup and serving
// errors so deferred cleanup and the telemetry flush in Execute still run.
func runServer(cmd *cobra.Command) error {
	ctx := cmd.Context()
	flags := cmd.Flags()
	debug, _ := flags.GetBool("debug")
	devMode, _ := flags.GetBool("dev")
	logger := logging.Ctx(ctx)

	realmConfig := NewDefaultServerConfig()
	if !devMode {
		var configPath string
		var err error
		if realmConfig, configPath, err = loadConfig(cmd); err != nil {
			return err
		}
		if configPath == "" {
			return fmt.Errorf("%w (or use --dev)", errNoConfig())
		}
		logger.InfoCtx(ctx).Str("config", configPath).Msg("using config file")
	}
	serverConfig := realmConfig.Server

	if serverConfig.LogLevel != "" && !debug {
		level, err := zerolog.ParseLevel(serverConfig.LogLevel)
		if err != nil {
			return fmt.Errorf("invalid logLevel %q", serverConfig.LogLevel)
		}
		zerolog.SetGlobalLevel(level)
	}

	var shutdownDelay time.Duration
	if serverConfig.ShutdownDelay != "" {
		var err error
		if shutdownDelay, err = time.ParseDuration(serverConfig.ShutdownDelay); err != nil || shutdownDelay < 0 {
			return fmt.Errorf("invalid shutdownDelay %q: want a duration such as \"5s\"", serverConfig.ShutdownDelay)
		}
	}

	portStr, _ := flags.GetString("port")
	if portStr == "" {
		portStr = serverConfig.Port
	}
	port, err := listenPort(portStr)
	if err != nil {
		return err
	}

	if (serverConfig.CertFile == "") != (serverConfig.KeyFile == "") {
		return errors.New("certFile must be used in conjunction with keyFile")
	}
	var certs *certReloader
	if serverConfig.CertFile != "" {
		// load now, so a bad certificate stops startup
		if certs, err = newCertReloader(ctx, serverConfig.CertFile, serverConfig.KeyFile); err != nil {
			return err
		}
	}

	logger.InfoCtx(ctx).Str("port", strconv.Itoa(port)).Str("certFile", serverConfig.CertFile).Str("keyFile", serverConfig.KeyFile).Str("storage", serverConfig.StorageType).Bool("inheritable", serverConfig.Inheritable).Bool("debug", debug).Msg("server options")

	if len(serverConfig.StorageOptions) > 0 {
		logger.DebugCtx(ctx).Any("options", redactOptions(serverConfig.StorageOptions)).Msg("storage options")
	}

	chambers, err := storage.Open(ctx, serverConfig.StorageType, serverConfig.StorageOptions, serverConfig.Inheritable)
	if err != nil {
		return err
	}
	defer chambers.Close(ctx)

	switch {
	case serverConfig.Auth == nil:
		logger.WarnCtx(ctx).Msg("AUTHENTICATION IS DISABLED: anyone who can reach this server can read and change every chamber. Add an \"auth\" block to the server config to require sign-in and API keys.")
	case len(serverConfig.Auth.Providers) == 0:
		logger.InfoCtx(ctx).Msg("no sign-in providers are configured: only API keys authenticate, and nobody can sign in to the UI")
	}

	hooks, err := webhooks.New(chambers, serverConfig.Webhooks)
	if err != nil {
		return fmt.Errorf("could not set up the webhooks: %w", err)
	}

	draining, drainStreams := make(chan struct{}), make(chan struct{})
	requestTimeout := realmhttp.DefaultHandlerTimeout
	drainPeriod := streamDrainPeriod
	if devMode {
		// nothing to hand over to: stop at once
		drainPeriod = 0
	}
	if serverConfig.MaxStreams < 0 {
		return fmt.Errorf("invalid maxStreams %d: want a positive number, or 0 for the default", serverConfig.MaxStreams)
	}
	if serverConfig.MaxSubtreeChambers < 0 {
		return fmt.Errorf("invalid maxSubtreeChambers %d: want a positive number, or 0 for the default", serverConfig.MaxSubtreeChambers)
	}
	resumeFor, err := resumeStreamsFor(serverConfig.ResumeStreamsFor)
	if err != nil {
		return err
	}
	executable, _ := os.Executable() // buildVersion reports that it cannot read it
	handler, err := realmhttp.NewHandler(ctx, realmhttp.HandlerConfig{Chambers: chambers, RequestTimeout: requestTimeout, Auth: serverConfig.Auth, Draining: draining, StreamDrain: realmhttp.StreamDrain{Start: drainStreams, Period: drainPeriod}, MaxStreams: serverConfig.MaxStreams, MaxSubtreeChambers: serverConfig.MaxSubtreeChambers, DisableSubtreeCompression: serverConfig.DisableSubtreeCompression, ResumeStreamsFor: resumeFor, HostnameHeader: serverConfig.HostnameHeader, Version: buildVersion(ctx, Version, executable), Webhooks: hooks})
	if err != nil {
		return err
	}
	// before the webhooks take their lease: a signal nobody waits for ends the
	// process without releasing it
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	// stopped once the server has shut down, and before the storage closes
	defer runInBackground(ctx, hooks.Run)()

	// Requests run under baseCtx, cancelled once Shutdown returns: its
	// streams drain and its requests finish first (see shutdown).
	baseCtx, cancelBase := context.WithCancel(ctx)
	defer cancelBase()
	// Request bodies and responses are bounded per request by the handler
	// (ReadTimeout and WriteTimeout would also cut off watch streams).
	server := &http.Server{
		Addr:              fmt.Sprintf(":%d", port),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
		ErrorLog:          serverErrorLog(logger),
		Protocols:         serverProtocols(),
	}
	if certs != nil {
		server.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: certs.GetCertificate}
	}
	drainOnShutdown(server, drainStreams)

	listener, err := net.Listen("tcp", server.Addr)
	if err != nil {
		return err
	}
	logger.InfoCtx(ctx).Msgf("Listening on port %d", port)
	served := make(chan error, 1)
	go func() {
		if certs == nil {
			served <- server.Serve(listener)
		} else {
			// the certificate comes from TLSConfig.GetCertificate
			served <- server.ServeTLS(listener, "", "")
		}
	}()

	select {
	case err := <-served:
		return err
	case sig := <-sigChan:
		logger.InfoCtx(ctx).Str("signal", sig.String()).Dur("delay", shutdownDelay).Msg("shutting down")
	}

	// Fail readiness first, and keep serving while load balancers notice.
	close(draining)
	time.Sleep(shutdownDelay)
	if err := shutdown(ctx, server, max(drainPeriod, requestTimeout+storage.UpdateGrace)+time.Second); err != nil {
		logger.ErrorCtx(ctx).Str("error", err.Error()).Msg("server did not shut down cleanly")
	}
	return nil
}

// serverProtocols returns net/http's defaults, and HTTP/2 without TLS: over
// it, a proxy that terminates TLS can carry many watch streams on one
// connection. Clients must start with HTTP/2: net/http ignores an Upgrade to
// it, with which a request could slip past a proxy's rules.
func serverProtocols() *http.Protocols {
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetHTTP2(true)
	p.SetUnencryptedHTTP2(true)
	return p
}

// runInBackground starts run, and returns a function that ends it (its
// context is then done) and waits until it has returned.
func runInBackground(ctx context.Context, run func(context.Context)) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

// streamDrainPeriod is how long a server takes, once it stops accepting
// connections at shutdown, to end its watch streams, each at a random
// moment, so their clients reconnect to other replicas a few at a time
// rather than all at once.
const streamDrainPeriod = 15 * time.Second

// drainOnShutdown makes server, once Shutdown has closed its listeners,
// start draining its watch streams (closing drainStreams; see
// realmhttp.StreamDrain), while requests in flight finish.
func drainOnShutdown(server *http.Server, drainStreams chan<- struct{}) {
	server.RegisterOnShutdown(func() { close(drainStreams) })
}

// shutdown waits up to wait for server's connections to finish, then closes
// the rest.
func shutdown(ctx context.Context, server *http.Server, wait time.Duration) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wait)
	defer cancel()
	if err := server.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return server.Close()
}

const defaultPort = 8080

func listenPort(setting string) (int, error) {
	if setting == "" {
		return defaultPort, nil
	}
	port, err := strconv.Atoi(setting)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("invalid port %q: want a number from 1 to 65535", setting)
	}
	return port, nil
}

// serverErrorLog routes what net/http logs itself (failed TLS handshakes,
// accept errors, misuse of a ResponseWriter) into the structured log.
func serverErrorLog(logger *logging.TracedLogger) *log.Logger {
	return log.New(serverLogWriter{logger}, "", 0)
}

type serverLogWriter struct{ logger *logging.TracedLogger }

func (w serverLogWriter) Write(p []byte) (int, error) {
	msg := strings.TrimSpace(string(p))
	event := w.logger.Warn()
	// clients that hang up mid-handshake (port scanners, TCP health checks)
	// are routine
	if strings.HasPrefix(msg, "http: TLS handshake error") || strings.Contains(msg, "error reading preface") {
		event = w.logger.Debug()
	}
	event.Str("source", "net/http").Msg(msg)
	return len(p), nil
}

var certCheckInterval = time.Minute

// certReloader serves the TLS certificate in certFile and keyFile, and loads
// it again when either file changes, so renewed certificates (from
// cert-manager or an ACME client, say) take effect without a restart.
type certReloader struct {
	certFile, keyFile string
	logger            *logging.TracedLogger

	mu      sync.Mutex
	cert    *tls.Certificate
	modTime time.Time
	checked time.Time
}

// newCertReloader loads the certificate in certFile and keyFile.
func newCertReloader(ctx context.Context, certFile, keyFile string) (*certReloader, error) {
	c := &certReloader{certFile: certFile, keyFile: keyFile, logger: logging.Ctx(ctx)}
	modTime, err := c.lastModified()
	if err != nil {
		return nil, err
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("could not load the TLS certificate: %w", err)
	}
	c.cert, c.modTime, c.checked = &cert, modTime, time.Now()
	return c, nil
}

func (c *certReloader) lastModified() (time.Time, error) {
	var latest time.Time
	for _, name := range []string{c.certFile, c.keyFile} {
		fi, err := os.Stat(name)
		if err != nil {
			return time.Time{}, fmt.Errorf("could not read the TLS certificate: %w", err)
		}
		if fi.ModTime().After(latest) {
			latest = fi.ModTime()
		}
	}
	return latest, nil
}

// GetCertificate implements tls.Config.GetCertificate. While the files cannot
// be read or do not hold a matching pair (in the middle of a renewal, say),
// it keeps serving the certificate it has.
func (c *certReloader) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.checked) < certCheckInterval {
		return c.cert, nil
	}
	c.checked = time.Now()
	modTime, err := c.lastModified()
	if err != nil {
		c.logger.Warn().Str("error", err.Error()).Msg("keeping the current TLS certificate")
		return c.cert, nil
	}
	if modTime.Equal(c.modTime) {
		return c.cert, nil
	}
	cert, err := tls.LoadX509KeyPair(c.certFile, c.keyFile)
	if err != nil {
		c.logger.Warn().Str("error", err.Error()).Msg("keeping the current TLS certificate")
		return c.cert, nil
	}
	c.cert, c.modTime = &cert, modTime
	c.logger.Info().Str("certFile", c.certFile).Msg("loaded a renewed TLS certificate")
	return c.cert, nil
}

func init() {
	serverCmd.Flags().String("port", "", "port to run server on")
	serverCmd.Flags().Bool("dev", false, "run server in dev mode")
	rootCmd.AddCommand(serverCmd)
}

// resumeStreamsFor returns [realmhttp.HandlerConfig.ResumeStreamsFor] as the
// setting of that name asks for it: "" leaves the default, and "0" turns
// resuming off.
func resumeStreamsFor(setting string) (time.Duration, error) {
	if setting == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(setting)
	switch {
	case err != nil || d < 0:
		return 0, fmt.Errorf("invalid resumeStreamsFor %q: want a duration such as \"6h\", or \"0\" to send reconnecting clients everything", setting)
	case d == 0:
		return -1, nil
	}
	return d, nil
}

// buildVersion returns the version that tells this server's build from any that
// may build views differently (see [realmhttp.HandlerConfig.Version]): a
// release's version or, since builds may share any other name, a hash of the
// executable.
func buildVersion(ctx context.Context, version, executable string) string {
	if v := "v" + version; semver.Canonical(v) == v && semver.Prerelease(v) == "" {
		return version
	}
	hash := sha256.New()
	f, err := os.Open(executable)
	if err == nil {
		defer f.Close()
		_, err = io.Copy(hash, f)
	}
	if err != nil {
		logging.Ctx(ctx).WarnCtx(ctx).Str("error", err.Error()).Msg("could not read this server's executable: a client can resume its stream only on the server it was connected to")
		return rand.Text()
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// redactOptions returns storage options safe to log. Only the options
// loggableOption names are logged, so any other, such as etcd's password, is
// masked, as is a value that mentions a password (a Postgres url's password
// or sslpassword, whether URL or keywords). A URL keeps its user but not its
// password, and a value whose user info does not parse is masked.
func redactOptions(options map[string]string) map[string]string {
	out := make(map[string]string, len(options))
	for k, v := range options {
		out[k] = redactOption(k, v)
	}
	return out
}

// redactOption returns the value of the storage option name as it may be
// logged.
func redactOption(name, value string) string {
	switch {
	case value == "":
		return value
	case !loggableOption(name), strings.Contains(strings.ToLower(value), "password"):
		return "xxxxx"
	case !strings.Contains(value, "@"):
		return value
	}
	if u, err := url.Parse(value); err == nil && u.User != nil {
		return u.Redacted()
	}
	// user info that did not parse, such as a password holding an
	// unescaped "/" or "#"
	return "xxxxx"
}

// loggableOption reports whether the storage option name never holds a
// secret. Every other option is masked in the log, so a backend that adds a
// secret option keeps it out of the log without being listed here; list its
// other options here to see them.
func loggableOption(name string) bool {
	switch name {
	case "shards", "life_window", "clean_window", // bigcache
		"cache", "source", // cacheable
		"endpoints", "prefix", "username", // etcd (and gcs's and s3's prefix)
		"ca_file", "cert_file", "key_file", // etcd
		"path",                                             // file, boltdb
		"bucket", "region", "endpoint", "force_path_style", // gcs, s3
		"url", "max_conns": // postgres
		return true
	}
	return false
}
