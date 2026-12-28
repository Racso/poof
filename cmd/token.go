package cmd

import (
	"fmt"
	"net/url"
	"os"

	"github.com/spf13/cobra"
)

var tokenCmd = &cobra.Command{
	Use:   "token",
	Short: "Manage per-project API tokens (admin)",
	Long: `Per-project API tokens let a person or a tool act on one project without
holding the global token.

  observe   read-only: status, logs, routing info
  change    everything observe can, plus anything whose effect stays inside the
            project (deploy, env, pause, managed volumes, configure except domain)

A project token is valid only for its own project and can never do admin work
(new projects, domains, Caddy snippets, networks, tokens). Creating, listing and
revoking tokens needs the global token.`,
}

var (
	tokenLevel string
	tokenName  string
)

var tokenCreateCmd = &cobra.Command{
	Use:   "create <project> --level observe|change [--name <label>]",
	Short: "Create a project token (shown once)",
	Args:  cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		if tokenLevel != "observe" && tokenLevel != "change" {
			fatal(`--level must be "observe" or "change"`)
		}
		var res map[string]interface{}
		payload := map[string]string{"project": args[0], "level": tokenLevel, "name": tokenName}
		if err := apiPost("/tokens", payload, &res); err != nil {
			fatal("%v", err)
		}
		fmt.Printf("✓ token %v created for %q (%s)\n\n", res["id"], args[0], tokenLevel)
		fmt.Printf("  %v\n\n", res["token"])
		fmt.Fprintln(os.Stderr, "  This token will not be shown again. Store it now; revoke it with `poof token revoke <id>`.")
	},
}

var tokenListCmd = &cobra.Command{
	Use:   "list [project]",
	Short: "List project tokens (never the secrets)",
	Args:  cobra.MaximumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		path := "/tokens"
		if len(args) == 1 {
			path += "?project=" + url.QueryEscape(args[0])
		}
		var tokens []map[string]interface{}
		if err := apiGet(path, &tokens); err != nil {
			fatal("%v", err)
		}
		if len(tokens) == 0 {
			fmt.Println("no project tokens")
			return
		}
		fmt.Printf("%-5s %-20s %-8s %-20s %-20s %s\n", "ID", "PROJECT", "LEVEL", "NAME", "CREATED", "LAST USED")
		for _, t := range tokens {
			used := "never"
			if s, _ := t["last_used_at"].(string); s != "" {
				used = s
			}
			fmt.Printf("%-5.0f %-20v %-8v %-20v %-20v %s\n", t["id"], t["project"], t["level"], t["name"], t["created_at"], used)
		}
	},
}

var tokenRevokeCmd = &cobra.Command{
	Use:   "revoke <id>",
	Short: "Revoke a project token",
	Args:  cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		if err := apiDelete("/tokens/" + url.PathEscape(args[0])); err != nil {
			fatal("%v", err)
		}
		fmt.Printf("✓ token %s revoked\n", args[0])
	},
}

func init() {
	tokenCreateCmd.Flags().StringVar(&tokenLevel, "level", "", "observe or change (required)")
	tokenCreateCmd.Flags().StringVar(&tokenName, "name", "", "label to recognise the token later")
	tokenCmd.AddCommand(tokenCreateCmd, tokenListCmd, tokenRevokeCmd)
	rootCmd.AddCommand(tokenCmd)
}
