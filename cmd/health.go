package cmd

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/steviebps/realm/client"
)

// healthTimeout is how long health waits for an answer: less than the
// Dockerfile's HEALTHCHECK --timeout, so that health says itself what is wrong.
const healthTimeout = 5 * time.Second

// maxHealthBody bounds how much of an answer health reads, which holds one
// line when realm wrote it.
const maxHealthBody = 1 << 10

var healthCmd = &cobra.Command{
	Use:   "health",
	Short: "Check that a realm server is up",
	Long: `Check that a realm server is up (GET /healthz), and fail when it is not, as a
container's health check does. A server whose storage is down is still up: ask
GET /readyz whether it should receive traffic.

It checks the server on this machine, at the port that the config file's
"server" section gives, or 8080. Pass --config when the server was given it.
To check another server, or one started with --port, pass --address. $` + AddressEnv + ` and client.address, which name the server
that realm client calls, are not used.`,
	// in place of the root command's, which also sets telemetry up: a check in
	// a container inherits the server's $REALM_TRACES, and would export a
	// trace each time, and wait for the collector
	PersistentPreRun: func(cmd *cobra.Command, _ []string) { setLogLevel(cmd) },
	Args:             cobra.NoArgs,
	SilenceUsage:     true,
	RunE:             func(cmd *cobra.Command, _ []string) error { return runHealth(cmd) },
}

func init() {
	rootCmd.AddCommand(healthCmd)
}

// runHealth asks the server that cmd's flags or config file name whether it
// is up, and returns why not.
func runHealth(cmd *cobra.Command) error {
	var config client.HttpClientConfig
	config.Address, _ = cmd.Flags().GetString("address")
	if config.Address == "" {
		var err error
		if config, err = localServer(cmd); err != nil {
			return err
		}
	}
	config.Timeout = healthTimeout
	c, err := client.NewHttpClient(&config)
	if err != nil {
		return err
	}
	// not /readyz: replacing a container does not bring its storage back
	req, err := c.NewAPIRequest(cmd.Context(), http.MethodGet, "/healthz", nil)
	if err != nil {
		return err
	}
	res, err := c.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxHealthBody))
	if err != nil {
		return err
	}
	answer := strings.TrimSpace(string(body))
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("the server at %s answered %s: %s", config.Address, res.Status, answer)
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), answer)
	return err
}

// localServer returns how to reach, on this machine, the server that the
// config file is for, or a server with the default settings when there is no
// config file.
func localServer(cmd *cobra.Command) (client.HttpClientConfig, error) {
	config, _, err := loadConfig(cmd)
	if err != nil {
		return client.HttpClientConfig{}, err
	}
	port, err := listenPort(config.Server.Port)
	if err != nil {
		return client.HttpClientConfig{}, err
	}
	host := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	if config.Server.CertFile == "" {
		return client.HttpClientConfig{Address: "http://" + host}, nil
	}
	tlsConfig, err := trustCertFile(config.Server.CertFile)
	if err != nil {
		return client.HttpClientConfig{}, fmt.Errorf("could not check the server by its TLS certificate: %w", err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsConfig
	return client.HttpClientConfig{Address: "https://" + host, Transport: transport}, nil
}

// trustCertFile returns the TLS configuration of a client that accepts, at
// whatever address, a server that presents the certificate in certFile, or
// another for the same host by an issuer in that file: a server goes on
// presenting its last certificate for a while after a renewal (see
// certReloader). The certificate must name a host as a subject alternative
// name.
func trustCertFile(certFile string) (*tls.Config, error) {
	data, err := os.ReadFile(certFile)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("%s holds no PEM certificates", certFile)
	}
	block, rest := pem.Decode(data)
	for block != nil && block.Type != "CERTIFICATE" {
		block, rest = pem.Decode(rest)
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, err
	}
	var name string
	switch {
	case len(leaf.DNSNames) > 0:
		name = leaf.DNSNames[0]
	case len(leaf.IPAddresses) > 0:
		name = leaf.IPAddresses[0].String()
	default:
		return nil, fmt.Errorf("%s names no host as a subject alternative name", certFile)
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: name}, nil
}
