// Package cli handles command arguments and human or JSON output for the library.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"text/tabwriter"

	"oretrace/internal/library"
)

func ImportProfiles(ctx context.Context, userAgent string, directory string, args []string, in io.Reader, out, stderr io.Writer) error {
	flags := flag.NewFlagSet("oretrace import", flag.ContinueOnError)
	flags.SetOutput(stderr)
	name := flags.String("name", "", "collection name")
	filename := flags.String("file", "", "read input from a file")
	hwid := flags.String("hwid", "", "use and save this device ID for this subscription")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("pipe the subscription URL into oretrace import or use --file")
	}
	if *hwid != "" && !library.ValidDeviceID(*hwid) {
		return errors.New("invalid Remnawave device ID")
	}
	group := library.CleanLabel(*name)
	source := ""
	if *filename != "" {
		f, err := os.Open(*filename)
		if err != nil {
			return errors.New("could not open import file")
		}
		defer f.Close()
		in = f
		source, _ = filepath.Abs(*filename)
		if group == "" {
			group = library.CleanLabel(filepath.Base(*filename))
		}
	}
	result, err := library.Import(ctx, directory, source, in, library.ImportOptions{
		Group: group, UserAgent: userAgent, HWID: *hwid, Named: *name != "",
	})
	if err != nil {
		return err
	}
	printImportResult(out, result)
	return nil
}

func printImportResult(out io.Writer, result library.ImportResult) {
	fmt.Fprintf(out, "Imported %d profile(s) into %s", result.Profiles, result.Group)
	if result.Skipped > 0 {
		fmt.Fprintf(out, " · skipped %d invalid or unsupported entries", result.Skipped)
	}
	fmt.Fprintln(out)
}

func ListSubscriptions(directory string, args []string, out io.Writer) error {
	if len(args) > 1 || (len(args) == 1 && args[0] != "--json") {
		return errors.New("usage: oretrace subscriptions [--json]")
	}
	subscriptions, err := library.LoadSubscriptions(directory)
	if err != nil {
		return err
	}
	if len(args) == 1 {
		return json.NewEncoder(out).Encode(subscriptions)
	}
	writer := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "ID\tCOLLECTION\tPROFILES\tLAST CONTENT UPDATE")
	for _, sub := range subscriptions {
		fmt.Fprintf(writer, "%s\t%s\t%d\t%s\n", sub.ID, sub.Group, sub.ProfileCount, sub.RefreshedAt.Format("2006-01-02 15:04 MST"))
	}
	return writer.Flush()
}

func RefreshSubscriptions(ctx context.Context, directory string, args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: oretrace refresh ID | --all")
	}
	subscriptions, err := library.LoadSubscriptions(directory)
	if err != nil {
		return err
	}
	if args[0] != "--all" {
		subscriptions = slices.DeleteFunc(subscriptions, func(sub library.SavedSubscription) bool { return sub.ID != args[0] })
	}
	if len(subscriptions) == 0 {
		return errors.New("no matching subscription; run oretrace subscriptions")
	}
	type outcome struct {
		library.ImportResult
		err       error
		attempted bool
	}
	results := make([]outcome, len(subscriptions))
	const maxConcurrentRefreshes = 4
	workers := min(maxConcurrentRefreshes, len(subscriptions))
	jobs := make(chan int, len(subscriptions))
	for i := range subscriptions {
		jobs <- i
	}
	close(jobs)
	var updates sync.WaitGroup
	for range workers {
		updates.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				result, err := library.RefreshSubscription(ctx, directory, subscriptions[i].ID)
				results[i] = outcome{ImportResult: result, err: err, attempted: true}
			}
		})
	}
	updates.Wait()
	var failures []error
	for i, result := range results {
		sub := subscriptions[i]
		switch {
		case !result.attempted || ctx.Err() != nil && errors.Is(result.err, ctx.Err()):
			continue
		case result.err != nil:
			failures = append(failures, fmt.Errorf("%s: %w", sub.Group, result.err))
		case result.Unchanged:
			fmt.Fprintf(out, "%s unchanged · %d saved profile(s)\n", sub.Group, result.Profiles)
		default:
			printImportResult(out, result.ImportResult)
		}
	}
	if err := ctx.Err(); err != nil {
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

func ListProfiles(profiles []library.Profile, args []string, out io.Writer) error {
	if len(args) > 1 || (len(args) == 1 && args[0] != "--json") {
		return errors.New("usage: oretrace list [--json]")
	}
	if len(args) == 1 {
		type summary struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			Group     string `json:"group"`
			Protocol  string `json:"protocol"`
			Transport string `json:"transport"`
			Security  string `json:"security"`
			Endpoint  string `json:"endpoint"`
		}
		results := make([]summary, 0, len(profiles))
		for _, p := range profiles {
			results = append(results, summary{p.ID, p.Name, p.Group, p.Protocol, p.Transport, p.Security, p.Endpoint})
		}
		return json.NewEncoder(out).Encode(results)
	}
	writer := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(writer, "ID\tNAME\tCOLLECTION\tPROTOCOL\tENDPOINT")
	for _, p := range profiles {
		fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\n", p.ID, p.Name, p.Group, p.Protocol, p.Endpoint)
	}
	return writer.Flush()
}
