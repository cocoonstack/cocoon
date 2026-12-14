package snapshot

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"text/tabwriter"
	"time"

	"github.com/projecteru2/core/log"
	"github.com/spf13/cobra"

	"github.com/cocoonstack/cocoon/api"
	"github.com/cocoonstack/cocoon/cmd/cliutil"
	"github.com/cocoonstack/cocoon/types"
	"github.com/cocoonstack/cocoon/utils"
)

type Handler struct {
	cliutil.BaseHandler
}

func (h Handler) Save(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	snapID, err := api.SaveSnapshot(ctx, conf, args[0], cliutil.FlagStr(cmd, "name"), cliutil.FlagStr(cmd, "description"))
	if err != nil {
		return err
	}
	if cliutil.WantJSON(cmd) {
		return cliutil.OutputJSONResult(api.SavedSnapshot(ctx, conf, snapID))
	}
	log.WithFunc("cmd.snapshot.save").Infof(ctx, "snapshot saved: %s", snapID)
	return nil
}

func (h Handler) List(cmd *cobra.Command, _ []string) error {
	format, err := cliutil.Format(cmd)
	if err != nil {
		return err
	}
	ctx, conf := h.Init(cmd)
	vmRef := cliutil.FlagStr(cmd, "vm")
	snapshots, err := api.ListSnapshots(ctx, conf, vmRef)
	if err != nil {
		return err
	}
	if len(snapshots) == 0 {
		if vmRef != "" {
			return printNoSnapshots(format, "No snapshots found for VM.")
		}
		return printNoSnapshots(format, "No snapshots found.")
	}

	return cliutil.OutputFormatted(cmd, snapshots, func(w *tabwriter.Writer) {
		fmt.Fprintln(w, "ID\tNAME\tCPU\tMEMORY\tDESCRIPTION\tCREATED") //nolint:errcheck
		for _, s := range snapshots {
			fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%s\t%s\n", //nolint:errcheck
				s.ID, s.Name, s.CPU,
				cliutil.FormatSize(s.Memory), s.Description,
				s.CreatedAt.Local().Format(time.DateTime))
		}
	})
}

func (h Handler) Inspect(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	return cliutil.OutputJSONResult(api.InspectSnapshot(ctx, conf, args[0]))
}

func (h Handler) Export(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	logger := log.WithFunc("cmd.snapshot.export")
	ref := args[0]
	output := cliutil.FlagStr(cmd, "output")
	useGzip := cliutil.FlagBool(cmd, "gzip")
	toDir := cliutil.FlagStr(cmd, "to-dir")

	if toDir != "" {
		logger.Infof(ctx, "exporting to dir %s ...", toDir)
		if err := api.ExportSnapshotToDir(ctx, conf, ref, toDir); err != nil {
			return err
		}
		logger.Infof(ctx, "exported: %s", toDir)
		return nil
	}

	stream, err := api.ExportSnapshot(ctx, conf, ref, useGzip)
	if err != nil {
		return err
	}
	defer stream.Close() //nolint:errcheck
	defer utils.CloseOnCancel(ctx, stream)()

	if output == "-" {
		if _, err = io.Copy(os.Stdout, stream); err != nil {
			return fmt.Errorf("write archive: %w", err)
		}
		return nil
	}

	if output == "" {
		snap, inspectErr := api.InspectSnapshot(ctx, conf, ref)
		if inspectErr != nil {
			return inspectErr
		}
		base := cmp.Or(snap.Name, snap.ID)
		ext := ".tar"
		if useGzip {
			ext = ".tar.gz"
		}
		output = base + ext
	}

	return writeArchive(ctx, output, stream)
}

func (h Handler) Import(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	logger := log.WithFunc("cmd.snapshot.import")
	name, description := cliutil.FlagStr(cmd, "name"), cliutil.FlagStr(cmd, "description")
	if err := api.CheckSnapshotName(ctx, conf, name); err != nil {
		return err
	}

	var r *os.File
	if len(args) > 0 {
		f, openErr := os.Open(args[0])
		if openErr != nil {
			return fmt.Errorf("open archive: %w", openErr)
		}
		defer f.Close() //nolint:errcheck
		r = f
		logger.Infof(ctx, "importing from %s ...", args[0])
	} else {
		r = os.Stdin
		logger.Info(ctx, "importing from stdin ...")
	}
	defer utils.CloseOnCancel(ctx, r)()

	snapID, err := api.ImportSnapshot(ctx, conf, r, name, description)
	if err != nil {
		return err
	}

	logger.Infof(ctx, "snapshot imported: %s", snapID)
	return nil
}

func (h Handler) RM(cmd *cobra.Command, args []string) error {
	ctx, conf := h.Init(cmd)
	logger := log.WithFunc("cmd.snapshot.rm")
	deleted, err := api.DeleteSnapshots(ctx, conf, args)
	for _, id := range deleted {
		logger.Infof(ctx, "deleted: %s", id)
	}
	if err != nil {
		return err
	}
	if len(deleted) == 0 {
		logger.Info(ctx, "no snapshots deleted")
	}
	return nil
}

func writeArchive(ctx context.Context, output string, stream io.Reader) (err error) {
	info, statErr := os.Lstat(output)
	special := statErr == nil && !info.Mode().IsRegular()
	f, err := os.Create(output) //nolint:gosec
	if err != nil {
		return fmt.Errorf("create output file: %w", err)
	}
	defer func() {
		if err = errors.Join(err, f.Close()); err != nil && !special {
			os.Remove(output) //nolint:errcheck,gosec
		}
	}()
	logger := log.WithFunc("cmd.snapshot.export")
	logger.Infof(ctx, "exporting to %s ...", output)
	if _, err = io.Copy(f, stream); err != nil {
		return fmt.Errorf("write archive: %w", err)
	}
	logger.Infof(ctx, "exported: %s", output)
	return nil
}

func printNoSnapshots(format, msg string) error {
	if format == cliutil.FormatJSON {
		return cliutil.OutputJSON([]*types.Snapshot{})
	}
	fmt.Println(msg)
	return nil
}
