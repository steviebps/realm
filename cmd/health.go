package cmd

import (
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/steviebps/realm/client"
)

// healthTimeout is how long health waits for an answer: longer than the
// server gives its storage to answer a probe, and less than the Dockerfile's
// HEALTHCHECK --timeout, so that health says itself what is wrong.
const healthTimeout = 5 * time.Second

// maxHealthBody bounds how much of an answer health reads, which holds one
// line when realm wrote it.
const maxHealthBody = 1 << 10

var healthCmd = &cobra.Command{
	Use:   "health",
	Short: "Check that a realm server is ready",
	Long: `Check that a realm server is ready to receive traffic (GET /readyz), and fail
when it is not, as a container's health check does.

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
// is ready, and returns why not.
func runHealth(cmd *cobra.Command) error {
	config := client.HttpClientConfig{Timeout: healthTimeout}
	config.Address, _ = cmd.Flags().GetString("address")
	if config.Address == "" {
		var err error
		if config.Address, err = localAddress(cmd); err != nil {
			return err
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		// The certificate names the server's public host, not the loopback
		// address asked here, and the request holds nothing secret.
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
		config.Transport = transport
	}
	c, err := client.NewHttpClient(&config)
	if err != nil {
		return err
	}
	req, err := c.NewAPIRequest(cmd.Context(), http.MethodGet, "/readyz", nil)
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
		return fmt.Errorf("the server at %s is not ready: %s: %s", config.Address, res.Status, answer)
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), answer)
	return err
}

// localAddress returns the address, on this machine, of the server that the
// config file is for, or of a server with the default settings when there is
// no config file.
func localAddress(cmd *cobra.Command) (string, error) {
	config, _, err := loadConfig(cmd)
	if err != nil {
		return "", err
	}
	port, err := listenPort(config.Server.Port)
	if err != nil {
		return "", err
	}
	scheme := "http"
	if config.Server.CertFile != "" {
		scheme = "https"
	}
	return scheme + "://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), nil
}
