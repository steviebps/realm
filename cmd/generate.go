package cmd

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/steviebps/realm/auth"
	"github.com/steviebps/realm/webhooks"
)

// generateCmd makes the credentials an operator gives realm, in the formats
// realm checks, so that nobody makes one up. See docs/design/auth.md,
// "Secrets".
var generateCmd = &cobra.Command{
	Use:   "generate",
	Short: "Make realm's secrets",
	Long: `Make the secrets a server's config refers to.

Store each in a secret manager, and refer to it from the config, as
"${REALM_SECRET}" or "${file:/run/secrets/realm}": realm refuses a secret
written into the config.`,
}

var generateSecret = &cobra.Command{
	Use:   "secret",
	Short: "Print a new server secret, for auth.secret",
	Long: `Print a new server secret, for auth.secret: realm_secret_ followed by 64
letters and digits. Every replica shares it, and realm derives from it the
key of its cookies and the key that signs the access log.`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		s, err := auth.NewSecret()
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), s)
		return err
	},
}

var generateAdminKey = &cobra.Command{
	Use:   "admin-key",
	Short: "Print a new admin key, then its hash, for auth.adminKeyHashes",
	Long: `Print a new admin key on the first line, and its hash on the second.

Give the key, realm_admin_ followed by 64 letters and digits, to the
automation that administers realm, which presents it as a bearer token. List
the hash, sha256: followed by 64 hex digits, in auth.adminKeyHashes: the
server's config never holds the key.`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		key, hash, err := auth.NewAdminKey()
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\n%s\n", key, hash)
		return err
	},
}

var generateWebhookSecret = &cobra.Command{
	Use:   "webhook-secret",
	Short: "Print a new webhook secret, for a webhook's secret",
	Long: `Print a new webhook secret, for the secret of one of server.webhooks: whsec_
followed by 32 random bytes in base64, the format of Standard Webhooks
libraries. Give it to realm, which signs the webhook's calls with it, and to
the website, which checks them.`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		_, err := fmt.Fprintln(cmd.OutOrStdout(), webhooks.NewSecret())
		return err
	},
}

func init() {
	generateCmd.AddCommand(generateSecret, generateAdminKey, generateWebhookSecret)
	rootCmd.AddCommand(generateCmd)
}
