package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/kong/koda/internal/assets"
	"github.com/kong/koda/internal/log"
	"github.com/kong/koda/internal/runtime"
)

// newCacheCmd manages the on-disk assets cache materialized by the
// internal/assets package. The cache stores /kong test-asset trees per
// (kong-version, source, ref) so containers can bind-mount them at runtime.
func newCacheCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cache",
		Short: "Inspect or clear the koda spec-assets cache",
		Long: `Manage the host-side cache of materialized Kong spec assets (the /kong tree
that koda bind-mounts into test containers). Entries are keyed by Kong
version, source (registry / pongo / local), and
the ref of the underlying content.`,
	}
	cmd.AddCommand(newCacheListCmd(), newCacheClearCmd(), newCachePathCmd(), newCacheOrphansCmd())
	return cmd
}

// newCacheOrphansCmd enumerates docker resources left behind by older koda
// releases whose container/image naming scheme predates the BuildSpec prefix.
// It is opt-in cleanup — listing only by default; --prune removes them.
func newCacheOrphansCmd() *cobra.Command {
	var prune bool
	var yes bool
	cmd := &cobra.Command{
		Use:   "orphans",
		Short: "List (or remove with --prune) docker resources left over from older koda releases",
		Long: `Detect docker containers, images, volumes, and networks that were named by
older koda releases (pre BuildSpec naming) and are no longer reachable via
'koda down'. Pass --prune to remove them.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			log.Init(flagVerbose, flagNoColor)
			cli, err := runtime.NewDockerClient()
			if err != nil {
				return err
			}
			ctx := context.Background()

			orphans, err := runtime.FindLegacyOrphans(ctx, cli)
			if err != nil {
				return err
			}
			if len(orphans) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No legacy koda resources found.")
				return nil
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "KIND\tNAME")
			for _, o := range orphans {
				fmt.Fprintf(tw, "%s\t%s\n", o.Kind, o.Name)
			}
			tw.Flush() //nolint:errcheck

			if !prune {
				fmt.Fprintln(cmd.OutOrStdout(), "Re-run with --prune to remove these resources.")
				return nil
			}
			if !yes {
				if !confirm(cmd.OutOrStdout(), os.Stdin, fmt.Sprintf("Remove %d legacy resources? [y/N] ", len(orphans))) {
					fmt.Fprintln(cmd.OutOrStdout(), "Aborted.")
					return nil
				}
			}
			removed := runtime.PruneLegacyOrphans(ctx, cli, orphans)
			fmt.Fprintf(cmd.OutOrStdout(), "Removed %d/%d legacy resources.\n", len(removed), len(orphans))
			return nil
		},
	}
	cmd.Flags().BoolVar(&prune, "prune", false, "Remove the listed resources instead of just printing them")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Skip confirmation prompt when --prune is set")
	return cmd
}

func newCacheListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List cached spec-asset entries",
		RunE: func(cmd *cobra.Command, _ []string) error {
			log.Init(flagVerbose, flagNoColor)
			cache, err := assets.NewCache()
			if err != nil {
				return err
			}
			entries, err := cache.ListEntries()
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Cache root: %s\n", cache.Root())
			if len(entries) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "(empty)")
				return nil
			}
			return writeCacheTable(cmd.OutOrStdout(), entries)
		},
	}
}

func newCacheClearCmd() *cobra.Command {
	var (
		kongVersion string
		source      string
		yes         bool
	)
	cmd := &cobra.Command{
		Use:   "clear",
		Short: "Remove cached spec-asset entries",
		Long: `Removes entries matching the given filters. With no flags, every entry is
removed. Pass --yes to skip the confirmation prompt.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			log.Init(flagVerbose, flagNoColor)
			cache, err := assets.NewCache()
			if err != nil {
				return err
			}

			filter := assets.Filter{KongVersion: kongVersion, Source: assets.Source(source)}
			if source != "" && !assets.Source(source).IsValid() {
				return fmt.Errorf("invalid --source %q (want one of: registry, pongo, local)", source)
			}

			if !yes {
				scope := "all cache entries"
				if !filter.IsEmpty() {
					scope = fmt.Sprintf("entries matching kong-version=%q source=%q", kongVersion, source)
				}
				if !confirm(cmd.OutOrStdout(), os.Stdin, fmt.Sprintf("Remove %s? [y/N] ", scope)) {
					fmt.Fprintln(cmd.OutOrStdout(), "Aborted.")
					return nil
				}
			}

			removed, err := cache.ClearEntries(filter)
			if err != nil {
				return err
			}
			if len(removed) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No matching cache entries found.")
				return nil
			}
			for _, e := range removed {
				fmt.Fprintf(cmd.OutOrStdout(), "Removed %s\n", e.Descriptor)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Cleared %d entries.\n", len(removed))
			return nil
		},
	}
	cmd.Flags().StringVar(&kongVersion, "kong-version", "", "Only clear entries for this Kong version")
	cmd.Flags().StringVar(&source, "source", "", "Only clear entries from this source (registry | pongo | local)")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Skip confirmation prompt")
	return cmd
}

func newCachePathCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "path",
		Short: "Print the cache root directory",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cache, err := assets.NewCache()
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), cache.Root())
			return nil
		},
	}
}

func writeCacheTable(w io.Writer, entries []assets.Entry) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "KONG\tSOURCE\tREF\tSIZE\tAGE\tPATH")
	for _, e := range entries {
		ref := e.Descriptor.Ref
		if ref == "" {
			ref = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			e.Descriptor.KongVersion,
			e.Descriptor.Source,
			ref,
			humanBytes(e.Meta.SizeBytes),
			humanAge(e.Meta.CreatedAt),
			e.Path,
		)
	}
	return tw.Flush()
}

func humanBytes(n int64) string {
	const (
		kb = 1 << 10
		mb = 1 << 20
		gb = 1 << 30
	)
	switch {
	case n >= gb:
		return fmt.Sprintf("%.1fG", float64(n)/float64(gb))
	case n >= mb:
		return fmt.Sprintf("%.1fM", float64(n)/float64(mb))
	case n >= kb:
		return fmt.Sprintf("%.1fK", float64(n)/float64(kb))
	default:
		return fmt.Sprintf("%dB", n)
	}
}

func humanAge(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

func confirm(out io.Writer, in io.Reader, prompt string) bool {
	fmt.Fprint(out, prompt)
	var answer string
	if _, err := fmt.Fscanln(in, &answer); err != nil {
		return false
	}
	// Trim CR / whitespace so Windows clients and pasted input still match.
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return true
	}
	return false
}
