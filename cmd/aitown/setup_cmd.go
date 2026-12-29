package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/provision"
	"github.com/spf13/cobra"
)

var (
	hubImagesRev       string
	hubImagesEnvFile   string
	hubImagesHubEnv    string
	hubImagesCheckOnly bool
	// syncHubImages is a test seam.
	syncHubImages = provision.SyncHubImages
)

// registryTokenEnv optionally authenticates the digest lookup against a private registry. It is read from the
// environment only, never from a flag, and never printed.
const registryTokenEnv = "AITOWN_REGISTRY_TOKEN"

var hubImagesSyncCmd = &cobra.Command{
	Use:   "hub-images-sync",
	Short: "Resolve and verify the CI-signed Hub image digests of a commit into the non-secret images env file",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		repository, prefix, err := provision.HubImagesSettings(hubImagesHubEnv)
		if err != nil {
			return err
		}
		if repository == "" || prefix == "" {
			return fmt.Errorf("AITOWN_REPOSITORY and AITOWN_IMAGE_PREFIX are required in %s or the environment", hubImagesHubEnv)
		}
		path := hubImagesEnvFile
		if path == "" {
			path = provision.HubImagesEnvPath()
		}
		report, err := syncHubImages(cmd.Context(), provision.HubImagesSyncOptions{
			Repository:    repository,
			ImagePrefix:   prefix,
			TargetRev:     hubImagesRev,
			ImagesEnvPath: path,
			RegistryToken: os.Getenv(registryTokenEnv),
			CheckOnly:     hubImagesCheckOnly,
		})
		if err != nil {
			return err
		}
		if flagJSON {
			return printJSON(report)
		}
		if report.Status == provision.HubImagesStatusWaitingCI {
			fmt.Fprintf(cmd.OutOrStdout(), "%s: not published yet for %s: %s\n", report.Status, report.Revision, strings.Join(report.Missing, ", "))
			return nil
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s: %d images at %s (%s)\n", report.Status, len(report.Digests), report.Revision, report.Path)
		return nil
	},
}

func init() {
	hubImagesSyncCmd.Flags().StringVar(&hubImagesRev, "rev", "", "Full 40-hex commit SHA whose CI-built images to use")
	hubImagesSyncCmd.Flags().StringVar(&hubImagesEnvFile, "images-env", "", "Images env file (default $AITOWN_IMAGES_ENV_FILE or "+provision.DefaultHubImagesEnvPath+")")
	hubImagesSyncCmd.Flags().StringVar(&hubImagesHubEnv, "hub-env", "/opt/aitown/hub/.env", "Hub dotenv file, read only")
	hubImagesSyncCmd.Flags().BoolVar(&hubImagesCheckOnly, "check-only", false, "Verify without writing")
	_ = hubImagesSyncCmd.MarkFlagRequired("rev")
	setupCmd.AddCommand(hubImagesSyncCmd)
}
