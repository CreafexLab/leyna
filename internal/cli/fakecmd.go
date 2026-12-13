package cli

import (
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/provider"
	"github.com/creafexlab/leyna/internal/provider/fake"
)

// fakeCmd provisions and manipulates the file-backed fake provider for the
// reproducible demo and integration tests. It never touches a real provider.
func (a *app) fakeCmd() *cobra.Command {
	var store, project, deny, allow, publish, from string
	c := &cobra.Command{
		Use:    "fake-provision --store DIR --project NS [SECRET...]",
		Short:  "Demo/test only: provision empty secrets in the fake provider, or toggle simulated IAM denial",
		Hidden: true,
		Args:   cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !filepath.IsAbs(store) || project == "" {
				return errs.New(errs.Usage, "--store (absolute) and --project are required")
			}
			s, err := fake.NewDir(store)
			if err != nil {
				return err
			}
			for _, sec := range args {
				if err := s.Create(provider.Ref{Provider: "fake", ProjectID: project, Secret: sec}); err != nil {
					return err
				}
			}
			// Simulated IAM: a .deny marker makes every call for that secret
			// fail with permission_denied, like a missing cloud role.
			if deny != "" {
				f, err := os.Create(filepath.Join(store, project, deny+".deny"))
				if err != nil {
					return errs.New(errs.Usage, "cannot create the deny marker")
				}
				f.Close()
			}
			if allow != "" {
				_ = os.Remove(filepath.Join(store, project, allow+".deny"))
			}
			// Test double only: publish a JSON bundle straight to the fake
			// store, bypassing the operator prod gate the real CLI enforces.
			if publish != "" {
				data, err := os.ReadFile(from)
				if err != nil {
					return errs.New(errs.Usage, "--from must name a readable JSON file")
				}
				b, err := bundle.ParseJSON(data, 64*1024)
				if err != nil {
					return err
				}
				ref := provider.Ref{Provider: "fake", ProjectID: project, Secret: publish}
				h, err := s.Head(cmd.Context(), ref)
				if err != nil {
					return err
				}
				if _, err := s.Publish(cmd.Context(), ref, h, b); err != nil {
					return err
				}
			}
			return nil
		},
	}
	c.Flags().StringVar(&store, "store", "", "fake store directory")
	c.Flags().StringVar(&project, "project", "", "fake namespace (settings.projectId)")
	c.Flags().StringVar(&deny, "deny", "", "simulate IAM denial for this secret")
	c.Flags().StringVar(&allow, "allow", "", "remove simulated IAM denial for this secret")
	c.Flags().StringVar(&publish, "publish", "", "publish --from FILE (JSON) to this secret (test double, no prod gate)")
	c.Flags().StringVar(&from, "from", "", "JSON bundle file for --publish")
	return c
}
