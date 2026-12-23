// Package images defines the cocoon image commands.
package images

import (
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/cmd/cliutil"
)

func Command(h Handler) *cobra.Command {
	imageCmd := cliutil.GroupCommand("image", "Manage images")
	listCmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List locally stored images (all backends)",
		Args:    cobra.NoArgs,
		RunE:    h.List,
	}
	cliutil.AddFormatFlag(listCmd)

	importCmd := &cobra.Command{
		Use:   "import NAME [FILE...]",
		Short: "Import an image from a file or stdin",
		Long: `Import a local file or stdin stream as a cocoon image.

Type is auto-detected from magic bytes (supports gzip-wrapped input):
  - qcow2 (QFI magic): converted to qcow2 v3 and stored as a cloud image
  - tar: converted to an EROFS layer in an OCI image

When FILE is omitted, data is read from stdin.
A qcow2 file whose content is already stored is matched by hash without a temp copy.
Multiple FILE arguments are treated as split qcow2 parts or multiple tar layers; they must be uncompressed.`,
		Args: cobra.MinimumNArgs(1),
		RunE: h.Import,
	}

	pullCmd := &cobra.Command{
		Use:   "pull IMAGE [IMAGE...]",
		Short: "Pull OCI image(s) or cloud image URL(s)",
		Args:  cobra.MinimumNArgs(1),
		RunE:  h.Pull,
	}
	pullCmd.Flags().Bool("force", false, "re-download a cloud-image URL whose content was replaced upstream (OCI tags are re-resolved on every pull)")
	cliutil.AddOutputFlag(pullCmd)

	imageCmd.AddCommand(
		pullCmd,
		importCmd,
		listCmd,
		&cobra.Command{
			Use:   "rm IMAGE [IMAGE...]",
			Short: "Delete locally stored image(s)",
			Args:  cobra.MinimumNArgs(1),
			RunE:  h.RM,
		},
		&cobra.Command{
			Use:   "inspect IMAGE",
			Short: "Show detailed image info (JSON)",
			Args:  cobra.ExactArgs(1),
			RunE:  h.Inspect,
		},
	)
	return imageCmd
}
