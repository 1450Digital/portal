package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/1450digital/portal/internal/broker"
	"github.com/1450digital/portal/internal/engine"
	"github.com/1450digital/portal/internal/home"
	"github.com/1450digital/portal/internal/mcp"
	"github.com/1450digital/portal/internal/relayclient"
	"github.com/1450digital/portal/internal/version"
)

func newSessionCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "session",
		Short: "Let an agent use this project's secrets without seeing them",
		Long: `A session lets an agent use one project's secrets through Portal's MCP
server (` + "`portal mcp`" + `). The agent can list the keys and run commands with
them set, with their values masked in the output; it can read a value only
for keys you allow with --reveal. Every use is logged, and revoking a
session stops it at the agent's next call.

  portal session new --name claude          in a project: prints the token
  portal session ls
  portal session log claude                 what it used
  portal session revoke claude

It keeps secrets out of the model's context and transcripts. It is not a
sandbox: a process running as you can read what you can.`,
	}
	cmd.AddCommand(newSessionNewCommand(), newSessionLsCommand(), newSessionRevokeCommand(), newSessionLogCommand())
	return cmd
}

func brokerStore() (*broker.Store, error) {
	h, err := home.Open()
	if err != nil {
		return nil, err
	}
	return broker.Open(h), nil
}

func newSessionNewCommand() *cobra.Command {
	var name, project, envName string
	var keys, reveal, files []string
	var ttl time.Duration
	cmd := &cobra.Command{
		Use:   "new",
		Short: "Make a session for an agent, scoped to this project",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			s, err := openSession(ctx, project)
			if err != nil {
				return err
			}
			rel, err := rootRelative(s.Project.Root, files)
			if err != nil {
				return err
			}
			if len(rel) == 0 {
				rel = engine.DefaultEnvFiles
			}
			src, err := s.EnvSource(ctx, envName)
			if err != nil {
				return err
			}
			env, used := src.Env(rel)
			if len(used) == 0 {
				return fmt.Errorf("none of %s is on Portal for this project: pick files with --file", strings.Join(rel, ", "))
			}
			keys, reveal = splitAll(keys), splitAll(reveal)
			for _, k := range append(slices.Clone(keys), reveal...) {
				if _, ok := env[k]; !ok {
					return fmt.Errorf("%s is not in %s", k, strings.Join(used, " + "))
				}
			}
			if len(keys) > 0 {
				for _, k := range reveal {
					if !slices.Contains(keys, k) {
						keys = append(keys, k)
					}
				}
			}
			st, err := brokerStore()
			if err != nil {
				return err
			}
			sess, token, err := st.Create(ctx, broker.Session{
				Name: name, ProjectID: s.Project.ID, VaultID: src.ID, Files: used, Keys: keys, Reveal: reveal,
			}, ttl)
			if err != nil {
				return err
			}
			n := len(keys)
			if n == 0 {
				n = len(env)
			}
			label := sess.Name
			if label == "" {
				label = sess.ID
			}
			of := path.Base(sess.ProjectID)
			if s.HasEnvs() {
				of += " (" + cmp.Or(envName, s.EnvName()) + ")"
			}
			fmt.Fprintf(out, "Session %s: %d %s of %s, until %s.", label, n, plural(n, "key", "keys"), of, sess.Expires.Local().Format("Jan 2 15:04"))
			if len(reveal) > 0 {
				fmt.Fprintf(out, " It may read %s.", strings.Join(reveal, ", "))
			} else {
				fmt.Fprint(out, " It can't read any value.")
			}
			exe := "portal"
			if p, err := os.Executable(); err == nil {
				exe = p
			}
			conf, _ := json.MarshalIndent(map[string]any{"mcpServers": map[string]any{"portal": map[string]any{
				"command": exe, "args": []string{"mcp"}, "env": map[string]string{broker.EnvToken: token},
			}}}, "", "  ")
			fmt.Fprintf(out, `

The token is shown once. Give it to the agent:

  Claude Code:
    claude mcp add portal -e %s=%s -- %s mcp

  Other MCP clients:
%s

  Or in a shell: %s=%s portal get <KEY>
`, broker.EnvToken, token, exe, indent(string(conf), "    "), broker.EnvToken, token)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "a name for the session, like the agent's")
	cmd.Flags().StringVar(&project, "project", "", "project name, if the repo has no git remote")
	cmd.Flags().StringVar(&envName, "env", "", "an environment's values, not this checkout's (the session keeps it, whatever the branch)")
	cmd.Flags().StringSliceVar(&keys, "keys", nil, "only these keys (default: every key in the files)")
	cmd.Flags().StringSliceVar(&reveal, "reveal", nil, "keys whose value the agent may read")
	cmd.Flags().StringArrayVarP(&files, "file", "f", nil, "env files (repeatable; default .env, then .env.local)")
	cmd.Flags().DurationVar(&ttl, "ttl", broker.DefaultTTL, "how long it lasts (at most 720h)")
	return cmd
}

func splitAll(in []string) []string {
	var out []string
	for _, s := range in {
		for _, k := range strings.Split(s, ",") {
			if k = strings.TrimSpace(k); k != "" && !slices.Contains(out, k) {
				out = append(out, k)
			}
		}
	}
	return out
}

func indent(s, pre string) string {
	return pre + strings.ReplaceAll(s, "\n", "\n"+pre)
}

func newSessionLsCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "ls",
		Short: "List this machine's agent sessions",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := brokerStore()
			if err != nil {
				return err
			}
			ss, err := st.List()
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(ss) == 0 {
				fmt.Fprintln(out, "No sessions. Make one in a project with `portal session new --name <agent>`.")
				return nil
			}
			now := time.Now()
			tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tNAME\tPROJECT\tKEYS\tREVEALS\tSTATE\tUNTIL")
			for _, s := range ss {
				keys := "all"
				if len(s.Keys) > 0 {
					keys = strings.Join(s.Keys, ",")
				}
				rev := "–"
				if len(s.Reveal) > 0 {
					rev = strings.Join(s.Reveal, ",")
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.ID, s.Name, path.Base(s.ProjectID), keys, rev, s.State(now), s.Expires.Local().Format("Jan 2 15:04"))
			}
			return tw.Flush()
		},
	}
}

func newSessionRevokeCommand() *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:   "revoke <name|id>",
		Short: "End a session now: the agent's next call is refused",
		Args: func(_ *cobra.Command, args []string) error {
			if all != (len(args) == 0) {
				return errors.New("name one session, or use --all")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := brokerStore()
			if err != nil {
				return err
			}
			which := ""
			if len(args) == 1 {
				which = args[0]
			}
			n, err := st.Revoke(cmd.Context(), which, all)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Revoked %d %s.\n", n, plural(n, "session", "sessions"))
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "revoke every active session")
	return cmd
}

func newSessionLogCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "log [name|id]",
		Short: "Show what agents used: every list, run, reveal and refusal",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := brokerStore()
			if err != nil {
				return err
			}
			id := ""
			if len(args) == 1 {
				ss, err := st.List()
				if err != nil {
					return err
				}
				for _, s := range ss {
					if s.ID == args[0] || s.Name == args[0] {
						id = s.ID
						break
					}
				}
				if id == "" {
					return fmt.Errorf("no session %q", args[0])
				}
			}
			evs, err := st.Events(id)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(evs) == 0 {
				fmt.Fprintln(out, "Nothing logged yet.")
				return nil
			}
			tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
			for _, e := range evs {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", e.At.Local().Format("Jan 2 15:04:05"), e.Session, e.Action, strings.Join(e.Keys, ","), e.Detail)
			}
			return tw.Flush()
		},
	}
}

// brokerSecrets reads a session's env files from its vault, with the device
// list brought up to date first: an MCP server runs for hours.
func brokerSecrets(e *engine.Engine) broker.Secrets {
	return func(ctx context.Context, s *broker.Session) (map[string]string, []string, error) {
		if err := e.SyncChain(ctx); err != nil && !relayclient.IsUnreachable(err) {
			return nil, nil, err
		}
		v, err := e.OpenVault(ctx, s.VaultID)
		if errors.Is(err, engine.ErrNoAccess) {
			return nil, nil, fmt.Errorf("this machine can no longer read %s", s.ProjectID)
		}
		if err != nil {
			return nil, nil, err
		}
		if v.Deleted {
			return nil, nil, fmt.Errorf("%s was deleted from Portal", s.ProjectID)
		}
		env, used := v.Env(s.Files)
		return env, used, nil
	}
}

func newMCPCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "mcp",
		Short: "Serve an agent session over MCP (stdio)",
		Long: `Run Portal's MCP server for the session in $` + broker.EnvToken + `. Agents start it
themselves from their MCP config: see ` + "`portal session new`" + `.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			token := os.Getenv(broker.EnvToken)
			if token == "" {
				return fmt.Errorf("$%s is not set: make a session with `portal session new`", broker.EnvToken)
			}
			st, err := brokerStore()
			if err != nil {
				return err
			}
			if _, err := st.Check(token); err != nil {
				return err
			}
			e, err := loadEngine(cmd.Context())
			if err != nil {
				return err
			}
			a := &broker.Agent{Store: st, Token: token, Secrets: brokerSecrets(e), Env: broker.BaseEnv()}
			srv := &mcp.Server{Name: "portal", Version: version.Version, Instructions: broker.Instructions, Tools: a.Tools()}
			return srv.Serve(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}
}

func newGetCommand() *cobra.Command {
	var name string
	var files []string
	cmd := &cobra.Command{
		Use:   "get <KEY>",
		Short: "Print one secret's value",
		Long: `Print a secret from this project's env files.

With $` + broker.EnvToken + ` set (an agent's session), it follows the session: only
keys it may reveal, and the read is logged.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, key := cmd.Context(), args[0]
			if token := os.Getenv(broker.EnvToken); token != "" {
				st, err := brokerStore()
				if err != nil {
					return err
				}
				e, err := loadEngine(ctx)
				if err != nil {
					return err
				}
				a := &broker.Agent{Store: st, Token: token, Secrets: brokerSecrets(e)}
				for _, t := range a.Tools() {
					if t.Name == "get_secret" {
						b, _ := json.Marshal(map[string]string{"key": key})
						v, err := t.Handle(ctx, b)
						if err != nil {
							return err
						}
						fmt.Fprintln(cmd.OutOrStdout(), v)
						return nil
					}
				}
			}
			s, err := openSession(ctx, name)
			if err != nil {
				return err
			}
			rel, err := rootRelative(s.Project.Root, files)
			if err != nil {
				return err
			}
			env, used, err := s.Env(rel)
			if err != nil {
				return err
			}
			v, ok := env[key]
			if !ok {
				return fmt.Errorf("%s is not in %s", key, strings.Join(used, " + "))
			}
			fmt.Fprintln(cmd.OutOrStdout(), v)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "project name, if the repo has no git remote")
	cmd.Flags().StringArrayVarP(&files, "file", "f", nil, "env file (repeatable; later files win)")
	return cmd
}
