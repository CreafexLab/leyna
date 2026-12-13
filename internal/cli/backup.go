package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"filippo.io/age"
	"github.com/spf13/cobra"

	"github.com/creafexlab/leyna/internal/backup"
	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/config"
	"github.com/creafexlab/leyna/internal/core"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/provider"
)

func (a *app) backupCmd() *cobra.Command {
	c := &cobra.Command{Use: "backup", Short: "Encrypted export and recovery with age"}
	c.AddCommand(a.backupCreateCmd(), a.backupRestoreCmd(), a.backupBatchCmd(), a.backupInspectCmd())
	return c
}

func (a *app) backupCreateCmd() *cobra.Command {
	var env, out string
	var force bool
	c := &cobra.Command{
		Use:   "create --out FILE.age",
		Short: "Export the published bundle, encrypted to the configured age recipients",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if out == "" {
				return errs.New(errs.Usage, "--out is required")
			}
			ws, t, err := a.target(env)
			if err != nil {
				return err
			}
			recips, err := backup.ParseRecipients(ws.Op.Backup.Recipients)
			if err != nil {
				return err
			}
			if err := core.AuthorizeProd(t, core.ActExport, a.prompt, "encrypted export to "+out); err != nil {
				return err
			}
			s, err := ws.ReadPublished(cmd.Context(), t)
			if err != nil {
				return err
			}
			plain := backup.Encode(backup.Meta{Project: t.Project, Environment: t.Env, Provider: t.Ref.Provider, Resource: t.Ref.String(), CreatedAt: time.Now()}, s.Head.Version, s.Bundle)
			if err := backup.Write(out, recips, plain, force); err != nil {
				return err
			}
			a.notice("Wrote encrypted archive of %s revision %s (%d variables) to %s.", t.Label(), s.Head.Version, s.Bundle.Len(), out)
			return nil
		},
	}
	envFlag(c, &env)
	c.Flags().StringVar(&out, "out", "", "output archive path (refuses to overwrite)")
	c.Flags().BoolVar(&force, "force", false, "replace an existing archive atomically")
	return c
}

func (a *app) readIdentities(path string) ([]age.Identity, error) {
	if path != "" {
		return backup.LoadIdentities(path)
	}
	v, err := a.prompt.ReadSecret("Paste the age identity (AGE-SECRET-KEY-…, hidden): ")
	if err != nil {
		return nil, errs.New(errs.Usage, "an identity is required").WithHint("pass --identity FILE (mode 0600) or run in a terminal")
	}
	return backup.ParseIdentities([]byte(v))
}

func (a *app) backupInspectCmd() *cobra.Command {
	var in, identity string
	c := &cobra.Command{
		Use:   "inspect --in FILE.age",
		Short: "Decrypt and validate an archive offline; print its metadata and names",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ids, err := a.readIdentities(identity)
			if err != nil {
				return err
			}
			m, _, _, err := backup.Read(in, ids)
			if err != nil {
				return err
			}
			return a.printJSON(m)
		},
	}
	c.Flags().StringVar(&in, "in", "", "archive path")
	c.Flags().StringVar(&identity, "identity", "", "age identity file (mode 0600); prompts if omitted")
	return c
}

func (a *app) backupRestoreCmd() *cobra.Command {
	var env, in, identity string
	c := &cobra.Command{
		Use:   "restore --in FILE.age [--env ENV]",
		Short: "Validate an archive completely, preview it and publish it as a new revision",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if in == "" {
				return errs.New(errs.Usage, "--in is required")
			}
			ids, err := a.readIdentities(identity)
			if err != nil {
				return err
			}
			// Authenticate and validate the whole archive before touching any target.
			meta, b, _, err := backup.Read(in, ids)
			if err != nil {
				return err
			}
			ws, t, err := a.target(env)
			if err != nil {
				return err
			}
			a.notice("Archive: %s/%s from %s, source version %s, created %s, %d names.",
				meta.Project, meta.Environment, meta.Resource, meta.SourceVersion, meta.CreatedAt.Local().Format(time.DateTime), len(meta.Names))
			if meta.Project != t.Project || meta.Environment != t.Env || meta.Resource != t.Ref.String() {
				a.notice("NOTE: the target differs from the archive's source: restoring into %s (%s).", t.Label(), t.Ref)
			}
			if !a.prompt.Interactive() {
				return errs.New(errs.Usage, "backup restore requires typed confirmation in a terminal")
			}
			return a.publishFlow(cmd.Context(), ws, t, writeOpts{action: core.ActRestore, what: "restore archive " + filepath.Base(in)}, func(core.Snapshot) (bundle.Bundle, error) {
				return b, nil
			})
		},
	}
	envFlag(c, &env)
	c.Flags().StringVar(&in, "in", "", "archive path")
	c.Flags().StringVar(&identity, "identity", "", "age identity file (mode 0600); prompts if omitted")
	return c
}

func (a *app) backupBatchCmd() *cobra.Command {
	var cfgPath string
	var allowNonRoot bool
	c := &cobra.Command{
		Use:   "batch --config /etc/leyna/backup.yaml",
		Short: "Scheduled job: export an explicit list of bundles; reports partial failures",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			j, err := config.LoadBackupJob(cfgPath, allowNonRoot)
			if err != nil {
				return err
			}
			recips, err := backup.ParseRecipients(j.Recipients)
			if err != nil {
				return err
			}
			if fi, err := os.Stat(j.OutDir); err != nil || !fi.IsDir() {
				return errs.Newf(errs.Config, "outDir %s does not exist", j.OutDir)
			}
			type result struct {
				ID      string      `json:"id"`
				OK      bool        `json:"ok"`
				Version string      `json:"version,omitempty"`
				File    string      `json:"file,omitempty"`
				Error   *errs.Error `json:"error,omitempty"`
			}
			var results []result
			failed := 0
			stamp := time.Now().UTC().Format("20060102T150405Z")
			clients := map[string]provider.Manager{}
			for _, bnd := range j.Bindings {
				r := result{ID: bnd.ID}
				err := func() error {
					m, ok := clients[bnd.Provider]
					if !ok {
						var err error
						m, _, err = core.OpenProvider(cmd.Context(), bnd.Provider, j.Providers.GCP, j.Providers.FakeStoreDir)
						if err != nil {
							return err
						}
						clients[bnd.Provider] = m
					}
					ref := provider.Ref{Provider: bnd.Provider, ProjectID: bnd.Settings.ProjectID, Secret: bnd.Secret}
					h, b, err := provider.ReadCurrent(cmd.Context(), m, ref)
					if err != nil {
						return err
					}
					out := filepath.Join(j.OutDir, fmt.Sprintf("%s-%s-v%s.age", bnd.ID, stamp, h.Version))
					plain := backup.Encode(backup.Meta{Project: bnd.Project, Environment: bnd.Env, Provider: bnd.Provider, Resource: ref.String(), CreatedAt: time.Now()}, h.Version, b)
					if err := backup.Write(out, recips, plain, false); err != nil {
						return err
					}
					r.Version, r.File = h.Version, out
					return nil
				}()
				if err != nil {
					r.Error = errs.Sanitize(err)
					failed++
				} else {
					r.OK = true
				}
				results = append(results, r)
			}
			if a.jsonOut {
				a.printJSON(map[string]any{"results": results, "failed": failed})
			} else {
				for _, r := range results {
					if r.OK {
						fmt.Fprintf(a.stdout, "ok    %s  version %s  %s\n", r.ID, r.Version, r.File)
					} else {
						fmt.Fprintf(a.stdout, "FAIL  %s  %s: %s\n", r.ID, r.Error.Category, r.Error.Message)
					}
				}
			}
			if failed > 0 {
				names := []string{}
				for _, r := range results {
					if !r.OK {
						names = append(names, r.ID)
					}
				}
				return errs.Newf(errs.Unavailable, "%d of %d backups failed: %s", failed, len(results), strings.Join(names, ", "))
			}
			return nil
		},
	}
	c.Flags().StringVar(&cfgPath, "config", "/etc/leyna/backup.yaml", "root-owned backup job configuration")
	c.Flags().BoolVar(&allowNonRoot, "allow-non-root-config", false, "accept a configuration owned by the current user (tests and demos only)")
	a.addJSON(c)
	return c
}
