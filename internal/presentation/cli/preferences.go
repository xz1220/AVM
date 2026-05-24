package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/xz1220/agent-vm/internal/app/model"
)

func newListCmd(deps Deps) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List profiles",
		RunE: func(c *cobra.Command, args []string) error {
			projectPath := currentWorkingDir()
			items, err := deps.Services.Preferences.ListProfiles(c.Context(), model.ListProfilesRequest{
				ProjectPath: projectPath,
			})
			if err != nil {
				return err
			}
			if globalFlags(c).JSON {
				return jsonWrite(c.OutOrStdout(), items)
			}
			return RenderProfileList(c.OutOrStdout(), items)
		},
	}
}

func newUseCmd(deps Deps) *cobra.Command {
	var (
		runtime string
		drift   string
		scope   string
	)
	cmd := &cobra.Command{
		Use:   "use <profile>",
		Short: "Choose the active profile",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			res, err := deps.Services.Preferences.Use(c.Context(), model.UseProfileRequest{
				Profile:     args[0],
				Runtime:     runtime,
				DriftPolicy: model.DriftPolicy(drift),
				Scope:       model.PreferenceScope(scope),
				ProjectPath: currentWorkingDir(),
			})
			if err != nil {
				return err
			}
			if globalFlags(c).JSON {
				return jsonWrite(c.OutOrStdout(), res)
			}
			return RenderUseResult(c.OutOrStdout(), res)
		},
	}
	cmd.Flags().StringVar(&runtime, "runtime", "", "remember runtime for this profile")
	cmd.Flags().StringVar(&drift, "drift", "", "remember drift policy: keep|merge|discard")
	cmd.Flags().StringVar(&scope, "scope", "user", "user|project")
	return cmd
}

func newDefaultsCmd(deps Deps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "defaults",
		Short: "View and edit sticky defaults",
		RunE: func(c *cobra.Command, args []string) error {
			view, err := deps.Services.Preferences.View(c.Context(), currentWorkingDir())
			if err != nil {
				return err
			}
			if globalFlags(c).JSON {
				return jsonWrite(c.OutOrStdout(), view)
			}
			return RenderPreferencesView(c.OutOrStdout(), view)
		},
	}
	cmd.AddCommand(newDefaultsSetCmd(deps))
	cmd.AddCommand(newDefaultsUnsetCmd(deps))
	cmd.AddCommand(newDefaultsExplainCmd(deps))
	return cmd
}

func newDefaultsSetCmd(deps Deps) *cobra.Command {
	var (
		profile string
		scope   string
	)
	cmd := &cobra.Command{
		Use:   "set <profile|runtime|drift> <value>",
		Short: "Set a sticky default",
		Args:  cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			view, err := deps.Services.Preferences.SetDefault(c.Context(), model.SetDefaultRequest{
				Field:       model.DefaultsField(args[0]),
				Value:       args[1],
				Profile:     profile,
				Scope:       model.PreferenceScope(scope),
				ProjectPath: currentWorkingDir(),
			})
			if err != nil {
				return err
			}
			if globalFlags(c).JSON {
				return jsonWrite(c.OutOrStdout(), view)
			}
			return RenderPreferencesView(c.OutOrStdout(), view)
		},
	}
	cmd.Flags().StringVar(&profile, "profile", "", "profile to scope runtime/drift defaults to")
	cmd.Flags().StringVar(&scope, "scope", "user", "user|project")
	return cmd
}

func newDefaultsUnsetCmd(deps Deps) *cobra.Command {
	var (
		profile string
		scope   string
	)
	cmd := &cobra.Command{
		Use:   "unset <profile|runtime|drift>",
		Short: "Unset a sticky default",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			view, err := deps.Services.Preferences.UnsetDefault(c.Context(), model.UnsetDefaultRequest{
				Field:       model.DefaultsField(args[0]),
				Profile:     profile,
				Scope:       model.PreferenceScope(scope),
				ProjectPath: currentWorkingDir(),
			})
			if err != nil {
				return err
			}
			if globalFlags(c).JSON {
				return jsonWrite(c.OutOrStdout(), view)
			}
			return RenderPreferencesView(c.OutOrStdout(), view)
		},
	}
	cmd.Flags().StringVar(&profile, "profile", "", "profile to scope runtime/drift defaults to")
	cmd.Flags().StringVar(&scope, "scope", "user", "user|project")
	return cmd
}

func newDefaultsExplainCmd(deps Deps) *cobra.Command {
	var (
		profile string
		runtime string
		drift   string
	)
	cmd := &cobra.Command{
		Use:   "explain",
		Short: "Explain how run defaults resolve",
		RunE: func(c *cobra.Command, args []string) error {
			explanation, err := deps.Services.Preferences.Explain(c.Context(), model.ExplainDefaultsRequest{
				Profile:     profile,
				Runtime:     runtime,
				DriftPolicy: model.DriftPolicy(drift),
				ProjectPath: currentWorkingDir(),
			})
			if err != nil {
				return err
			}
			if globalFlags(c).JSON {
				return jsonWrite(c.OutOrStdout(), explanation)
			}
			return RenderResolutionExplanation(c.OutOrStdout(), explanation)
		},
	}
	cmd.Flags().StringVar(&profile, "profile", "", "profile to explain")
	cmd.Flags().StringVar(&runtime, "runtime", "", "runtime override to explain")
	cmd.Flags().StringVar(&drift, "drift", "", "drift override to explain")
	return cmd
}

func currentWorkingDir() string {
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return wd
}

func resolutionLabel(v model.ResolvedValue) string {
	if v.Value == "" {
		return fmt.Sprintf("(from %s)", v.Source)
	}
	return fmt.Sprintf("%s (from %s)", v.Value, v.Source)
}
