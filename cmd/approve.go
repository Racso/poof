package cmd

import (
	"fmt"

	"github.com/spf13/cobra"
)

var approveCmd = &cobra.Command{
	Use:   "approve <name> <commit-sha>",
	Short: "Approve a commit for a project that requires approval",
	Long: `Approve one commit (the full 40-character sha) for a project configured with
--requires-approval yes. The approval is single use and expires after an hour.

If a build of that commit already reported in, it is held on the server and
deploys now. Otherwise it deploys when the workflow reports in.`,
	Args: cobra.ExactArgs(2),
	Run: func(cmd *cobra.Command, args []string) {
		name, sha := args[0], args[1]
		var result map[string]interface{}
		if err := apiPost("/projects/"+name+"/approve", map[string]interface{}{"commit": sha}, &result); err != nil {
			fatal("%v", err)
		}
		switch result["status"] {
		case "deployed":
			fmt.Printf("✓ approved and deployed %s at %s\n", name, sha)
		default:
			fmt.Printf("✓ approved %s for %s\n", sha, name)
			if note, ok := result["note"].(string); ok {
				fmt.Printf("  %s\n", note)
			}
		}
	},
}

func init() {
	rootCmd.AddCommand(approveCmd)
}
