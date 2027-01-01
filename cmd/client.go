package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/steviebps/realm/api"
	"github.com/steviebps/realm/client"
	"github.com/steviebps/realm/helper/logging"
	realmhttp "github.com/steviebps/realm/http"
	"github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/utils"
	"go.opentelemetry.io/otel"
)

// TokenEnv names the environment variable the CLI reads an API key from.
const TokenEnv = "REALM_TOKEN"

// AddressEnv names the environment variable the CLI reads the server address
// from.
const AddressEnv = "REALM_ADDRESS"

// clientTimeout bounds each of the CLI's requests. It outlasts the server's
// own limit on a write, so that the CLI reports the server's answer to one that
// storage did not finish, which says that the change may have been made.
const clientTimeout = realmhttp.DefaultHandlerTimeout + storage.UpdateGrace + 5*time.Second

// clientCmd represents the client command
var clientCmd = &cobra.Command{
	Use:   "client",
	Short: "Realm server client",
	Long:  "Client for invoking various operations on a realm server",
}

func init() {
	rootCmd.AddCommand(clientCmd)
	rootCmd.PersistentFlags().StringP("address", "a", "", "address of realm server (or set $"+AddressEnv+")")
	rootCmd.PersistentFlags().String("token", "", "API key for the realm server (or set $"+TokenEnv+")")
}

// newClient returns an HTTP client for the server named by --address,
// $REALM_ADDRESS, or the config file's client.address, authenticated with
// --token, $REALM_TOKEN, or the config file's client.token. The config file is
// optional; see findConfig for where it is looked for.
func newClient(cmd *cobra.Command) (*client.HttpClient, error) {
	flags := cmd.Flags()
	realmConfig, configPath, err := loadConfig(cmd)
	if err != nil {
		return nil, err
	}
	if configPath != "" {
		logging.Ctx(cmd.Context()).DebugCtx(cmd.Context()).Str("config", configPath).Msg("using config file")
	}

	addr, _ := flags.GetString("address")
	if addr == "" {
		addr = os.Getenv(AddressEnv)
	}
	if addr == "" {
		addr = realmConfig.Client.Address
	}
	if addr == "" {
		return nil, errors.New("must specify an address for the realm server: pass --address, set $" + AddressEnv + ", or set client.address in the config file")
	}

	token, _ := flags.GetString("token")
	if token == "" {
		token = os.Getenv(TokenEnv)
	}
	if token == "" {
		// Unlike the server, the CLI takes a reference to an unset variable
		// for no token, so that it works against a server without auth.
		var err error
		token, _, err = utils.ResolveRef(realmConfig.Client.Token)
		if err != nil && !errors.Is(err, utils.ErrEmptyRef) {
			return nil, fmt.Errorf("client.token: %w", err)
		}
	}
	return client.NewHttpClient(&client.HttpClientConfig{Address: addr, Token: token, Timeout: clientTimeout})
}

// chamberPathArg validates the single chamber path argument the client
// subcommands take, showing usage only when the argument count is wrong.
func chamberPathArg(cmd *cobra.Command, args []string) error {
	if err := cobra.ExactArgs(1)(cmd, args); err != nil {
		cmd.SilenceUsage = false
		return err
	}
	if err := storage.ValidateChamberPath(args[0]); err != nil {
		return fmt.Errorf("invalid path specified: %s, %w", args[0], err)
	}
	return nil
}

// chamberRequest describes the one request a client subcommand makes.
type chamberRequest struct {
	// verb names the operation in spans and messages ("get", "list", ...).
	verb   string
	method string
	// path is the chamber path, unescaped; query, if set, is the request's
	// query string.
	path string
	// endpoint, if set, is the server path requested instead of the chamber
	// at path, such as "/v1/keys"; path then only names it in messages.
	endpoint string
	query    string
	body     []byte
	header   http.Header
	// statusErr, if set, may turn a response status into an error before the
	// body is read.
	statusErr func(status int) error
	// onBehalfOf, if set, names the user the request is made for
	// (client.WithOnBehalfOf).
	onBehalfOf *string
	// print writes the response's data to standard output.
	print bool
	// handle, if set, receives the response's data instead.
	handle func(data json.RawMessage) error
}

// addOnBehalfOfFlag adds --on-behalf-of to cmd, a chamber write.
func addOnBehalfOfFlag(cmd *cobra.Command) {
	cmd.Flags().String("on-behalf-of", "", "user the change is made for, recorded in history beside the key (X-Realm-On-Behalf-Of); with auth on, needs a delegate key")
}

// onBehalfOf returns the user cmd's --on-behalf-of names, or nil when it is
// not given. A blank one is returned too, for the server to refuse: a script
// whose user went missing should fail, not record a change that names nobody.
func onBehalfOf(cmd *cobra.Command) *string {
	if !cmd.Flags().Changed("on-behalf-of") {
		return nil
	}
	user, _ := cmd.Flags().GetString("on-behalf-of")
	return &user
}

// runChamberRequest performs r against the server named by cmd's flags,
// printing the response's data if r.print. It fails with the server's errors,
// or with the status of a response that is not a success but holds none.
func runChamberRequest(cmd *cobra.Command, r chamberRequest) error {
	ctx, span := otel.Tracer("github.com/steviebps/realm").Start(cmd.Context(), "cmd client "+r.verb)
	defer span.End()
	logger := logging.Ctx(ctx)
	fail := func(err error) error {
		logger.ErrorCtx(ctx).Msg(err.Error())
		return err
	}

	c, err := newClient(cmd)
	if err != nil {
		return fail(err)
	}
	if r.onBehalfOf != nil {
		ctx = client.WithOnBehalfOf(ctx, *r.onBehalfOf)
	}
	var body io.Reader
	if r.body != nil {
		body = bytes.NewReader(r.body)
	}
	var req *http.Request
	if r.endpoint != "" {
		req, err = c.NewAPIRequest(ctx, r.method, r.endpoint, body)
	} else {
		req, err = c.NewRequest(ctx, r.method, r.path, body)
	}
	if err != nil {
		return fail(err)
	}
	// kept apart from the path, which NewRequest escapes: a "?" in a
	// chamber's name is part of the name
	req.URL.RawQuery = r.query
	maps.Copy(req.Header, r.header)
	res, err := c.Do(req)
	if err != nil {
		return fail(err)
	}
	defer res.Body.Close()
	if r.statusErr != nil {
		if err := r.statusErr(res.StatusCode); err != nil {
			return err
		}
	}

	var httpRes api.HTTPErrorAndDataResponse
	readErr := utils.ReadInterfaceWith(res.Body, &httpRes)
	if len(httpRes.Errors) > 0 {
		logger.ErrorCtx(ctx).Msgf("could not %s %q: %s", r.verb, r.path, httpRes.Errors)
		return errors.New(strings.Join(httpRes.Errors, "; "))
	}
	// A proxy in front of the server may refuse the request without realm's
	// errors, or any body at all, which reads as an empty response.
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return fail(fmt.Errorf("could not %s %q: the server answered %s", r.verb, r.path, res.Status))
	}
	if readErr != nil {
		logger.ErrorCtx(ctx).Str("error", readErr.Error()).Msgf("could not read response for %s: %q", r.verb, r.path)
		return readErr
	}
	if r.handle != nil {
		return r.handle(httpRes.Data)
	}
	if r.print {
		if err := utils.WriteInterfaceWith(cmd.OutOrStdout(), httpRes.Data, true); err != nil {
			return fail(err)
		}
	}
	return nil
}
