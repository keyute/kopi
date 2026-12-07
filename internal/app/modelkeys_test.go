package app

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/keyute/kopi/internal/pigruntime"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/subagent"
)

type fakeChecker struct {
	errs    map[string]error
	checked []string
}

func (f *fakeChecker) Check(_ context.Context, o pigruntime.OpenOptions) error {
	f.checked = append(f.checked, o.Model)
	return f.errs[o.Model]
}

func keyRules(t *testing.T, sources ...policy.Source) *policy.Rules {
	t.Helper()
	rules, err := policy.NewRules(t.TempDir(), t.TempDir(), map[string]policy.ToolSpec{"Workflow": {}, "Agent": {}}, sources...)
	require.NoError(t, err)
	return rules
}

func TestCheckModelKeysChecksNothingUnset(t *testing.T) {
	fake := &fakeChecker{}

	require.NoError(t, CheckModelKeys(t.Context(), ModelKeys{Check: fake, Rules: keyRules(t)}))

	assert.Empty(t, fake.checked)
}

func TestCheckModelKeysReportsTheFirstFailure(t *testing.T) {
	boom := errors.New("boom")
	fake := &fakeChecker{errs: map[string]error{"a/small": boom, "b/classifier": errors.New("later")}}

	err := CheckModelKeys(t.Context(), ModelKeys{
		Check: fake, Rules: keyRules(t), SmallModel: "a/small", ClassifierOn: true, ClassifierModel: "b/classifier",
		Origins: map[string]string{"smallModel": "flags"},
	})

	var keyErr *ModelKeyError
	require.ErrorAs(t, err, &keyErr)
	assert.Equal(t, &ModelKeyError{Key: "smallModel", Ref: "a/small", Origin: "flags", Err: boom}, keyErr)
	assert.ErrorIs(t, err, boom)
	assert.Equal(t, []string{"a/small"}, fake.checked)
}

func TestCheckModelKeysOrder(t *testing.T) {
	fake := &fakeChecker{}

	require.NoError(t, CheckModelKeys(t.Context(), ModelKeys{
		Check: fake, Rules: keyRules(t), SmallModel: "a/small", WorkflowModel: "a/workflow", ClassifierOn: true, ClassifierModel: "a/classifier",
		Agents: []subagent.Definition{{Model: "a/agent"}},
	}))

	assert.Equal(t, []string{"a/small", "a/workflow", "a/classifier", "a/agent"}, fake.checked)
}

func TestCheckModelKeysWorkflowModel(t *testing.T) {
	for _, tc := range []struct {
		name       string
		unattended bool
		rules      []policy.Source
		want       bool
	}{
		{name: "interactive", want: true},
		{name: "interactive and denied", rules: []policy.Source{{Deny: []string{"Workflow"}}}},
		{name: "unattended", unattended: true},
		{name: "unattended and allowed", unattended: true, rules: []policy.Source{{Allow: []string{"Workflow"}}}, want: true},
		{name: "unattended, allowed and denied", unattended: true, rules: []policy.Source{{Allow: []string{"Workflow"}}, {Deny: []string{"Workflow"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeChecker{}
			in := ModelKeys{Check: fake, Unattended: tc.unattended, Rules: keyRules(t, tc.rules...), WorkflowModel: "a/workflow"}

			require.NoError(t, CheckModelKeys(t.Context(), in))

			if tc.want {
				assert.Equal(t, []string{"a/workflow"}, fake.checked)
			} else {
				assert.Empty(t, fake.checked)
			}
		})
	}
}

func TestCheckModelKeysClassifierModelNeedsTheClassifier(t *testing.T) {
	for _, on := range []bool{false, true} {
		fake := &fakeChecker{}

		require.NoError(t, CheckModelKeys(t.Context(), ModelKeys{Check: fake, Rules: keyRules(t), ClassifierOn: on, ClassifierModel: "a/classifier"}))

		assert.Equal(t, on, len(fake.checked) == 1, "classifier on: %v", on)
	}
}

func TestCheckModelKeysLetsTheLoginSupplyTheSessionProvidersCredential(t *testing.T) {
	noCredential := fmt.Errorf("provider: %w", pigruntime.ErrNoCredential)
	for _, tc := range []struct {
		name       string
		unattended bool
		model      string
		wantErr    bool
	}{
		{name: "interactive, same provider", model: "a/m1"},
		{name: "interactive, other provider", model: "b/m1", wantErr: true},
		{name: "unattended, same provider", unattended: true, model: "a/m1", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeChecker{errs: map[string]error{"a/small": noCredential}}

			err := CheckModelKeys(t.Context(), ModelKeys{Check: fake, Unattended: tc.unattended, Rules: keyRules(t), Model: tc.model, SmallModel: "a/small"})

			if tc.wantErr {
				assert.ErrorIs(t, err, pigruntime.ErrNoCredential)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestCheckModelKeysAgentDefinitions(t *testing.T) {
	boom := errors.New("boom")
	removeAgent := policy.Source{Deny: []string{"Agent"}}
	for _, tc := range []struct {
		name        string
		def         subagent.Definition
		rules       []policy.Source
		unattended  bool
		wantChecked bool
		want        *ModelKeyError
	}{
		{name: "no model", def: subagent.Definition{Path: "a.md"}},
		{name: "model checked", def: subagent.Definition{Path: "a.md", Model: "a/m"}, wantChecked: true, want: &ModelKeyError{Path: "a.md", Ref: "a/m", Err: boom}},
		{name: "malformed model", def: subagent.Definition{Path: "a.md", Model: "nope"}, want: &ModelKeyError{Path: "a.md", Ref: "nope"}},
		{name: "bad effort", def: subagent.Definition{Path: "a.md", Effort: "huge", Model: "a/m"}, want: &ModelKeyError{Path: "a.md", Effort: true}},
		{name: "agent removed", def: subagent.Definition{Path: "a.md", Model: "a/m"}, rules: []policy.Source{removeAgent}, unattended: true},
		{name: "agent removed but workflows callable", def: subagent.Definition{Path: "a.md", Model: "a/m"}, rules: []policy.Source{removeAgent}, wantChecked: true, want: &ModelKeyError{Path: "a.md", Ref: "a/m", Err: boom}},
		{name: "malformed model with agent removed", def: subagent.Definition{Path: "a.md", Model: "nope"}, rules: []policy.Source{removeAgent}, unattended: true, want: &ModelKeyError{Path: "a.md", Ref: "nope"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeChecker{errs: map[string]error{"a/m": boom}}

			err := CheckModelKeys(t.Context(), ModelKeys{Check: fake, Unattended: tc.unattended, Rules: keyRules(t, tc.rules...), Agents: []subagent.Definition{tc.def}})

			assert.Equal(t, tc.wantChecked, len(fake.checked) == 1)
			if tc.want == nil {
				assert.NoError(t, err)
				return
			}
			var keyErr *ModelKeyError
			require.ErrorAs(t, err, &keyErr)
			assert.Equal(t, tc.want.Path, keyErr.Path)
			assert.Equal(t, tc.want.Ref, keyErr.Ref)
			assert.Equal(t, tc.want.Effort, keyErr.Effort)
			assert.Empty(t, keyErr.Key)
			if tc.want.Err != nil {
				assert.Equal(t, tc.want.Err, keyErr.Err)
			} else {
				assert.Error(t, keyErr.Err)
			}
		})
	}
}

func TestSameProviderNoCredential(t *testing.T) {
	noCredential := fmt.Errorf("provider: %w", pigruntime.ErrNoCredential)
	for _, tc := range []struct {
		name       string
		err        error
		model, sub string
		want       bool
	}{
		{name: "same provider", err: noCredential, model: "a/m1", sub: "a/m2", want: true},
		{name: "other provider", err: noCredential, model: "a/m1", sub: "b/m2"},
		{name: "other error", err: pigruntime.ErrUnknownModel, model: "a/m1", sub: "a/m2"},
		{name: "unknown id without credential", err: fmt.Errorf("provider %q: %w (%w)", "a", pigruntime.ErrNoCredential, pigruntime.ErrUnknownModel), model: "a/m1", sub: "a/m2"},
		{name: "unset model", err: noCredential, model: "", sub: "a/m2", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, sameProviderNoCredential(tc.err, tc.model, tc.sub))
		})
	}
}
