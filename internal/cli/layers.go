package cli

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/envfile"
)

// envFileFor picks the env file keys belong to: --file if given, else the
// first default env file on Portal that has them all, else .env.
func envFileFor(s *engine.Session, file string, keys []string) (string, error) {
	if file != "" {
		paths, err := rootRelative(s.Project.Root, []string{file})
		if err != nil {
			return "", err
		}
		return paths[0], nil
	}
	for _, f := range engine.DefaultEnvFiles {
		l := s.Vault.Latest(f)
		if l == nil {
			continue
		}
		have := envfile.Parse(l.Content)
		all := true
		for _, k := range keys {
			if _, ok := have.Get(k); !ok && !slices.Contains(s.Kept(f), k) {
				all = false
			}
		}
		if all {
			return f, nil
		}
	}
	return engine.DefaultEnvFiles[0], nil
}

func newKeepCommand() *cobra.Command {
	var name, file string
	cmd := &cobra.Command{
		Use:   "keep [KEY[=VALUE]...]",
		Short: "Keep this machine's own value for a key",
		Long: `Keep this machine's own value for keys of an env file. A kept key keeps
the value it has here: changes from other machines leave it alone, and
edits to it here stay on this machine. Other machines keep the shared value.

  portal keep                  # list the keys each machine keeps
  portal keep PORT             # keep PORT's current value on this machine
  portal keep PORT=3001        # set it, and keep it
  portal unkeep PORT           # back to the shared value

Use it for values that belong to one machine: a port, a local database URL,
your own API key on your laptop.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			s, err := openSession(cmd.Context(), name)
			if err != nil {
				return err
			}
			if len(args) == 0 {
				return listKept(out, s)
			}
			var keys []string
			values := map[string]string{}
			for _, a := range args {
				k, v, set := strings.Cut(a, "=")
				keys = append(keys, k)
				if set {
					values[k] = v
				}
			}
			path, err := envFileFor(s, file, keys)
			if err != nil {
				return err
			}
			c, err := s.Keep(cmd.Context(), path, keys, values)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "%s: %s %s on %s; other machines keep the shared value.\n", c.Path, strings.Join(c.Keys, ", "), plural(len(c.Keys), "is its own value", "are its own values"), s.Engine().Device.Public().Name)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "project name, if the repo has no git remote")
	cmd.Flags().StringVar(&file, "file", "", "the env file (default: .env, or .env.local if the keys are there)")
	return cmd
}

func newUnkeepCommand() *cobra.Command {
	var name, file string
	cmd := &cobra.Command{
		Use:   "unkeep KEY...",
		Short: "Go back to the shared value for a key",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSession(cmd.Context(), name)
			if err != nil {
				return err
			}
			path := file
			if path == "" {
				for _, f := range engine.DefaultEnvFiles {
					if kept := s.Kept(f); len(kept) > 0 && slices.Contains(kept, args[0]) {
						path = f
						break
					}
				}
			}
			if path, err = envFileFor(s, path, args); err != nil {
				return err
			}
			c, err := s.Unkeep(cmd.Context(), path, args)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %s %s the shared value again on this machine.\n", c.Path, strings.Join(c.Keys, ", "), plural(len(c.Keys), "takes", "take"))
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "project name, if the repo has no git remote")
	cmd.Flags().StringVar(&file, "file", "", "the env file (default: the one that keeps the key)")
	return cmd
}

// listKept prints which machines keep their own value for which keys.
func listKept(out io.Writer, s *engine.Session) error {
	me := s.Engine().Device.Public().Name
	tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	found := false
	for _, f := range s.Vault.Paths() {
		for _, k := range s.Vault.Keys(f) {
			if len(k.KeptBy) == 0 {
				continue
			}
			found = true
			who := make([]string, len(k.KeptBy))
			for i, m := range k.KeptBy {
				who[i] = m
				if m == me {
					who[i] = m + " (this machine)"
				}
			}
			fmt.Fprintf(tw, "  %s\t%s\tkept by %s\n", f, k.Key, strings.Join(who, ", "))
		}
	}
	if !found {
		fmt.Fprintln(out, "No machine keeps its own values in this project. `portal keep KEY` keeps one here.")
		return nil
	}
	return tw.Flush()
}

func newUndoCommand() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "undo [file]",
		Short: "Take back the last change this machine sent",
		Long: `Take back the newest change this machine sent to the project (or to one
file), keeping every change made since by any machine. Run it again to redo.
If a key it changed has been changed again since, nothing is undone.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openSession(cmd.Context(), name)
			if err != nil {
				return err
			}
			path := ""
			if len(args) == 1 {
				paths, err := rootRelative(s.Project.Root, args)
				if err != nil {
					return err
				}
				path = paths[0]
			}
			changes, err := s.Undo(cmd.Context(), path)
			printChanges(cmd.OutOrStdout(), changes)
			return err
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "project name, if the repo has no git remote")
	return cmd
}

func newLogCommand() *cobra.Command {
	var name string
	var n int
	cmd := &cobra.Command{
		Use:   "log [file]",
		Short: "Show recent changes: files, keys, machines, never values",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			s, err := openSession(cmd.Context(), name)
			if err != nil {
				return err
			}
			path := ""
			if len(args) == 1 {
				paths, err := rootRelative(s.Project.Root, args)
				if err != nil {
					return err
				}
				path = paths[0]
			}
			h := s.Vault.History()
			tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
			shown := 0
			for i := len(h) - 1; i >= 0 && shown < n; i-- {
				c := h[i]
				if path != "" && c.Path != path {
					continue
				}
				shown++
				fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", c.At.Local().Format(logTime(c.At)), c.Path, describeChange(c), c.By)
			}
			if shown == 0 {
				fmt.Fprintln(out, "No changes yet.")
				return nil
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "project name, if the repo has no git remote")
	cmd.Flags().IntVarP(&n, "number", "n", 20, "how many changes to show")
	return cmd
}

func logTime(t time.Time) string {
	if time.Since(t) < 20*time.Hour {
		return "15:04"
	}
	return "Jan 2 15:04"
}

// describeChange says what a version changed, by key name.
func describeChange(c engine.FileChange) string {
	var parts []string
	if c.Machine != "" {
		if len(c.Added) > 0 {
			parts = append(parts, "keeps its own "+strings.Join(c.Added, ", "))
		}
		if len(c.Changed) > 0 {
			parts = append(parts, "changed its own "+strings.Join(c.Changed, ", "))
		}
		if len(c.Removed) > 0 {
			parts = append(parts, "back to shared "+strings.Join(c.Removed, ", "))
		}
		return strings.Join(parts, "; ") // by the machine itself, named in the next column
	}
	if c.Op == "delete" {
		return "deleted"
	}
	if len(c.Added) > 0 {
		parts = append(parts, "added "+strings.Join(c.Added, ", "))
	}
	if len(c.Changed) > 0 {
		parts = append(parts, "changed "+strings.Join(c.Changed, ", "))
	}
	if len(c.Removed) > 0 {
		parts = append(parts, "removed "+strings.Join(c.Removed, ", "))
	}
	if len(parts) == 0 {
		return "updated"
	}
	return strings.Join(parts, "; ")
}
