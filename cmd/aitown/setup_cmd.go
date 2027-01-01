package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/provision"
	"github.com/spf13/cobra"
)

var (
	brightImagesRev       string
	brightImagesEnvFile   string
	brightImagesBrightEnv string
	brightImagesCheckOnly bool
	brightImagesAgents    bool
	// syncBrightImages is a test seam.
	syncBrightImages = provision.SyncBrightImages
)

// registryTokenEnv optionally authenticates the digest lookup against a private registry. It is read from the
// environment only, never from a flag, and never printed.
const registryTokenEnv = "AITOWN_REGISTRY_TOKEN"

var brightImagesSyncCmd = &cobra.Command{
	Use:   "bright-images-sync",
	Short: "Resolve and verify the CI-signed Bright image digests of a commit into the non-secret images env file",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		repository, prefix, err := provision.BrightImagesSettings(brightImagesBrightEnv)
		if err != nil {
			return err
		}
		if repository == "" || prefix == "" {
			return fmt.Errorf("AITOWN_REPOSITORY and AITOWN_IMAGE_PREFIX are required in %s or the environment", brightImagesBrightEnv)
		}
		path := brightImagesEnvFile
		if path == "" {
			path = provision.BrightImagesEnvPath()
		}
		report, err := syncBrightImages(cmd.Context(), provision.BrightImagesSyncOptions{
			KeyPath:       os.Getenv("AITOWN_SIGNING_PUBLIC_KEY_FILE"),
			Repository:    repository,
			ImagePrefix:   prefix,
			TargetRev:     brightImagesRev,
			ImagesEnvPath: path,
			RegistryToken: os.Getenv(registryTokenEnv),
			IncludeAgents: brightImagesAgents,
			CheckOnly:     brightImagesCheckOnly,
		})
		if err != nil {
			return err
		}
		if flagJSON {
			return printJSON(report)
		}
		if report.Status == provision.BrightImagesStatusWaitingCI {
			fmt.Fprintf(cmd.OutOrStdout(), "%s: not published yet for %s: %s\n", report.Status, report.Revision, strings.Join(report.Missing, ", "))
			return nil
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s: %d images at %s (%s)\n", report.Status, len(report.Digests), report.Revision, report.Path)
		return nil
	},
}

func init() {
	brightImagesSyncCmd.Flags().StringVar(&brightImagesRev, "rev", "", "Full 40-hex commit SHA whose CI-built images to use")
	brightImagesSyncCmd.Flags().StringVar(&brightImagesEnvFile, "images-env", "", "Images env file (default $AITOWN_IMAGES_ENV_FILE or "+provision.DefaultBrightImagesEnvPath+")")
	brightImagesSyncCmd.Flags().StringVar(&brightImagesBrightEnv, "bright-env", "/opt/aitown/nodes/bright/.env", "Bright dotenv file, read only")
	brightImagesSyncCmd.Flags().BoolVar(&brightImagesCheckOnly, "check-only", false, "Verify without writing")
	brightImagesSyncCmd.Flags().BoolVar(&brightImagesAgents, "agents", false, "Also resolve and verify the four agent images the default overlay installs (bright_agents_enabled); add agent-agy when bright_agy_enabled")
	_ = brightImagesSyncCmd.MarkFlagRequired("rev")
	setupCmd.AddCommand(brightImagesSyncCmd)
}
