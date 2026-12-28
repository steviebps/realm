package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/steviebps/realm/auth"
)

// clientKeys manages API keys through a running server. Only administrators
// may: an admin key whose hash the server config lists, in practice, since
// signed-in users manage keys in the UI.
var clientKeys = &cobra.Command{
	Use:   "keys",
	Short: "Manage API keys",
	Long: `Manage the API keys of a running server.

Only an administrator may manage keys, so --token (or $REALM_TOKEN) must be
an admin key whose hash the server config lists in auth.adminKeyHashes (see
realm generate admin-key). Signed-in administrators can also manage keys in
the UI.`,
}

var clientKeysCreate = &cobra.Command{
	Use:          "create",
	Short:        "Create an API key and print its token",
	SilenceUsage: true,
	Args:         cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		flags := cmd.Flags()
		name, _ := flags.GetString("name")
		access, _ := flags.GetString("access")
		path, _ := flags.GetString("path")
		catalog, _ := flags.GetBool("catalog")
		delegate, _ := flags.GetBool("delegate")
		var attrs map[string]string
		if flags.Changed("attr") {
			rawAttrs, _ := flags.GetStringArray("attr")
			var err error
			attrs, err = parseKeyAttributes(rawAttrs)
			if err != nil {
				return err
			}
		}
		body, err := json.Marshal(auth.NewKeyRequest{Name: name, Access: auth.Access(access), Path: path, Catalog: catalog, Delegate: delegate, Attributes: attrs})
		if err != nil {
			return err
		}
		return runChamberRequest(cmd, chamberRequest{
			verb: "create key", method: http.MethodPost, path: "/v1/keys", endpoint: "/v1/keys", body: body,
			handle: func(data json.RawMessage) error {
				var created struct {
					Key   auth.Key `json:"key"`
					Token string   `json:"token"`
				}
				if err := json.Unmarshal(data, &created); err != nil {
					return err
				}
				k := created.Key
				kind := string(k.Access)
				if k.Delegate {
					kind = "delegate " + kind
				}
				capability := ""
				if k.Catalog {
					capability = ", which may label catalog values"
				}
				if len(k.Attributes) > 0 {
					capability += ", fixing " + formatKeyAttributes(k.Attributes)
				}
				cmd.PrintErrf("created %s key %q (%s) for %s%s — the token is shown only once:\n", kind, k.Name, k.ID, k.Path, capability)
				_, err := fmt.Fprintln(cmd.OutOrStdout(), created.Token)
				return err
			},
		})
	},
}

var clientKeysList = &cobra.Command{
	Use:          "list",
	Short:        "List API keys",
	SilenceUsage: true,
	Args:         cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runChamberRequest(cmd, chamberRequest{
			verb: "list keys", method: http.MethodGet, path: "/v1/keys", endpoint: "/v1/keys",
			handle: func(data json.RawMessage) error {
				var list []auth.Key
				if err := json.Unmarshal(data, &list); err != nil {
					return err
				}
				w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
				// the capabilities come last, so the columns before them stay where they were
				_, _ = fmt.Fprintln(w, "ID\tNAME\tACCESS\tPATH\tCREATED\tBY\tCATALOG\tDELEGATE\tATTRIBUTES")
				for _, k := range list {
					_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", k.ID, k.Name, k.Access, k.Path, k.CreatedAt.Format("2006-01-02 15:04"), k.CreatedBy, yesNo(k.Catalog), yesNo(k.Delegate), formatKeyAttributes(k.Attributes))
				}
				return w.Flush()
			},
		})
	},
}

// yesNo shows whether a key has a capability.
func yesNo(has bool) string {
	if has {
		return "yes"
	}
	return "no"
}

func parseKeyAttributes(raw []string) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	attrs := make(map[string]string, len(raw))
	for _, entry := range raw {
		name, value, ok := strings.Cut(entry, "=")
		if !ok {
			return nil, fmt.Errorf("invalid --attr %q: want name=value", entry)
		}
		attrs[name] = value
	}
	return attrs, nil
}

func formatKeyAttributes(attrs map[string]string) string {
	if len(attrs) == 0 {
		return "-"
	}
	names := make([]string, 0, len(attrs))
	for name := range attrs {
		names = append(names, name)
	}
	slices.Sort(names)
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = name + "=" + attrs[name]
	}
	return strings.Join(parts, ", ")
}

var clientKeysRevoke = &cobra.Command{
	Use:          "revoke <id>",
	Short:        "Revoke an API key",
	SilenceUsage: true,
	Args:         cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		endpoint := "/v1/keys/" + url.PathEscape(args[0])
		if err := runChamberRequest(cmd, chamberRequest{verb: "revoke key", method: http.MethodDelete, path: endpoint, endpoint: endpoint}); err != nil {
			return err
		}
		cmd.PrintErrf("revoked key %s\n", args[0])
		return nil
	},
}

func init() {
	clientKeysCreate.Flags().String("name", "", "a name describing who uses the key (required)")
	clientKeysCreate.Flags().String("access", string(auth.AccessRead), `"evaluate" for browsers, "read" for server SDKs, "write" for automation`)
	clientKeysCreate.Flags().String("path", "/", "chamber path the key is limited to, including its children")
	clientKeysCreate.Flags().Bool("catalog", false, `let a "read" or "write" key label values in the attribute catalog, whatever its path`)
	clientKeysCreate.Flags().Bool("delegate", false, "let a write key name the user it acts for (X-Realm-On-Behalf-Of), which history records as the key's claim")
	clientKeysCreate.Flags().StringArray("attr", nil, "fix an evaluation context attribute as name=value (evaluate keys only; repeatable)")
	_ = clientKeysCreate.MarkFlagRequired("name")

	clientKeys.AddCommand(clientKeysCreate, clientKeysList, clientKeysRevoke)
	clientCmd.AddCommand(clientKeys)
}
