package main

import (
	awfrun "github.com/dwwescalelol/awf-cli/internal/run"
	"github.com/spf13/cobra"
)

// recordCmd serves the record tool to an agent that awf run starts. It is
// not for direct use.
func recordCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "record-server",
		Short:  "Serve the artifact record tool on stdio for awf run",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			file, _ := cmd.Flags().GetString("file")
			names, _ := cmd.Flags().GetStringArray("artifact")
			return awfrun.ServeRecords(cmd.Context(), file, names)
		},
	}
	cmd.Flags().String("file", "", "the file records are appended to")
	cmd.Flags().StringArray("artifact", nil, "an artifact the task declares")
	cmd.MarkFlagRequired("file")
	return cmd
}
