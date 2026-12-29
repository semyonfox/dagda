package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/mattn/go-isatty"

	"github.com/semyonfox/dagda/engine/internal/ingest"
	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/semyonfox/dagda/engine/internal/projectmeta"
	"github.com/semyonfox/dagda/engine/internal/report"
)

func cmdExport(args []string) int {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var agents stringList
	fs.Var(&agents, "agent", "")
	noCache := fs.Bool("no-cache", false, "")
	var output string
	fs.StringVar(&output, "output", "", "")
	fs.StringVar(&output, "o", "", "")
	positional, err := parseFlags(fs, args)
	if err == flag.ErrHelp {
		printHelp("export")
		return 0
	}
	if err != nil {
		return commandError("export", err)
	}
	if len(positional) > 0 {
		return commandError("export", fmt.Errorf("export accepts no arguments; use --output FILE"))
	}
	for _, agent := range agents {
		if !ingest.KnownAgent(agent) {
			return commandError("export", fmt.Errorf("unknown agent %q; use `dagda agents` to list supported identifiers", agent))
		}
		if reason := ingest.SourceLimitation(agent); reason != "" {
			return commandError("export", fmt.Errorf("%s: %s", agent, reason))
		}
	}

	if output == "" && (isatty.IsTerminal(os.Stdout.Fd()) || isatty.IsCygwinTerminal(os.Stdout.Fd())) {
		return commandError("export", fmt.Errorf("export writes compressed records; use --output FILE or pipe it into dagda --import -"))
	}
	scanners := ingest.Available(agents...)
	if len(scanners) == 0 {
		return failed(noSources(agents))
	}
	progress := startProgress(os.Stderr, progressEnabled(false), "Finding agent logs...")
	defer progress.Stop()
	res, _, err := scanLocal(context.Background(), progress, scanners, *noCache, time.Time{})
	progress.Stop()
	if err != nil {
		return failed(err)
	}
	defer res.Wait()
	printWarnings(res.Errors)
	lineage, lineageErr := projectmeta.LoadProjectLineage(context.Background())
	if lineageErr != nil {
		fmt.Fprintf(os.Stderr, "dagda: warning: %v\n", lineageErr)
	}
	turns := res.Turns
	res.Turns = nil // the deferred Wait would keep the whole scan alive during compression
	report.AttachRemotes(turns, lineage)
	if output == "" {
		err = ingest.WriteRecords(os.Stdout, turns)
	} else {
		err = writeRecordsFile(output, turns)
	}
	if err != nil {
		return failed(err)
	}
	return 0
}

func writeRecordsFile(path string, turns []*model.Record) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := ingest.WriteRecords(tmp, turns); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
