package app

import (
	"context"
	"errors"
	"strings"

	"github.com/keyute/kopi/internal/config"
	"github.com/keyute/kopi/internal/pigruntime"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/subagent"
)

// ModelChecker reports why a model could not be opened; *pigruntime.Runtime
// is one.
type ModelChecker interface {
	Check(ctx context.Context, o pigruntime.OpenOptions) error
}

// ModelKeys are the settings CheckModelKeys reads.
type ModelKeys struct {
	Check ModelChecker
	// Unattended is Config.Unattended: without a human, no login follows the
	// check.
	Unattended bool
	// Model is the configured session model.
	Model           string
	SmallModel      string
	WorkflowModel   string
	ClassifierModel string
	ClassifierOn    bool
	Rules           *policy.Rules
	Agents          []subagent.Definition
	// Origins names the layer that set each config key.
	Origins map[string]string
}

// ModelKeyError is the first model setting that failed its start check.
type ModelKeyError struct {
	// Key is the config key; empty for an agent definition.
	Key string
	// Path is the agent definition file; empty for a config key.
	Path string
	// Effort is true when the definition's effort failed, not its model.
	Effort bool
	// Ref is the model as written.
	Ref string
	// Origin is the layer that set Key; empty for a definition.
	Origin string
	Err    error
}

func (e *ModelKeyError) Error() string { return e.Err.Error() }

func (e *ModelKeyError) Unwrap() error { return e.Err }

// CheckModelKeys checks, at start, the model each set key and each agent
// definition names, and returns the first failure as a *ModelKeyError.
// smallModel is always checked; workflows.model only where Workflow can become
// callable; classifier.model only with the classifier on. A definition's
// effort is parsed, and its model is checked when the Agent tool or
// workflow agents can use it. With a human at the terminal, a missing
// credential of the session model's own provider is left to the first-run
// login.
func CheckModelKeys(ctx context.Context, in ModelKeys) error {
	check := func(key, ref string) error {
		if err := in.check(ctx, ref); err != nil {
			return &ModelKeyError{Key: key, Ref: ref, Origin: in.Origins[key], Err: err}
		}
		return nil
	}
	if in.SmallModel != "" {
		if err := check("smallModel", in.SmallModel); err != nil {
			return err
		}
	}
	// Workflow agents run only where Workflow can become callable.
	workflowCallable := !in.Rules.Removes("Workflow") && (!in.Unattended || in.Rules.Allows("Workflow"))
	if workflowCallable && in.WorkflowModel != "" {
		if err := check("workflows.model", in.WorkflowModel); err != nil {
			return err
		}
	}
	if in.ClassifierOn && in.ClassifierModel != "" {
		if err := check("classifier.model", in.ClassifierModel); err != nil {
			return err
		}
	}
	for _, def := range in.Agents {
		if def.Effort != "" {
			if _, err := pigruntime.ParseEffort(def.Effort); err != nil {
				return &ModelKeyError{Path: def.Path, Effort: true, Err: err}
			}
		}
		if def.Model == "" {
			continue
		}
		_, _, err := config.ParseModelRef(def.Model)
		// A definition's model serves the Agent tool and workflow agents.
		if err == nil && (!in.Rules.Removes("Agent") || workflowCallable) {
			err = in.check(ctx, def.Model)
		}
		if err != nil {
			return &ModelKeyError{Path: def.Path, Ref: def.Model, Err: err}
		}
	}
	return nil
}

func (in ModelKeys) check(ctx context.Context, ref string) error {
	err := in.Check.Check(ctx, pigruntime.OpenOptions{Model: ref})
	if err == nil || !in.Unattended && sameProviderNoCredential(err, in.Model, ref) {
		return nil
	}
	return err
}

// sameProviderNoCredential reports whether err is the missing credential of
// the provider a configured model shares with model; in fullscreen the
// first-run login of model supplies it. An unknown id is not skipped: nothing
// rechecks it after the login.
func sameProviderNoCredential(err error, model, sub string) bool {
	provider, _, _ := strings.Cut(model, "/")
	subProvider, _, _ := strings.Cut(sub, "/")
	return errors.Is(err, pigruntime.ErrNoCredential) && !errors.Is(err, pigruntime.ErrUnknownModel) && provider == subProvider
}
