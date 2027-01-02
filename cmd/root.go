// Package cmd is Kopi's command line: the flags and subcommands, and the
// wiring that opens a session and hands it to a frontend.
package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/lmittmann/tint"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/keyute/kopi/internal/app"
	"github.com/keyute/kopi/internal/classifier"
	"github.com/keyute/kopi/internal/config"
	"github.com/keyute/kopi/internal/event"
	"github.com/keyute/kopi/internal/headless"
	"github.com/keyute/kopi/internal/history"
	"github.com/keyute/kopi/internal/instruction"
	"github.com/keyute/kopi/internal/pigruntime"
	"github.com/keyute/kopi/internal/policy"
	"github.com/keyute/kopi/internal/sandbox"
	"github.com/keyute/kopi/internal/subagent"
	"github.com/keyute/kopi/internal/tool"
	"github.com/keyute/kopi/internal/trust"
	"github.com/keyute/kopi/internal/tui"
)

const (
	joinTimeout = 5 * time.Second
	// historyLimit is how many prompts are kept for each workspace.
	historyLimit = 100
)

func Execute() {
	if err := newRoot().Execute(); err != nil {
		fmt.Fprintf(os.Stderr, "kopi: %v\n", err)
		os.Exit(1)
	}
}

// newRoot builds the whole command tree; tests execute it in-process.
func newRoot() *cobra.Command {
	root := rootCmd()
	root.AddCommand(versionCmd())
	root.AddCommand(configCmd())
	root.AddCommand(loginCmd())
	root.AddCommand(mcpCmd())
	root.AddCommand(logoutCmd())
	root.AddCommand(sandboxListenCmd())
	return root
}

func rootCmd() *cobra.Command {
	var resumeID string
	var cont, printOnly, trustRun bool
	var allowed, disallowed, addDirs []string
	var resumeToken, outputFormat string
	cmd := &cobra.Command{
		Use:           "kopi [prompt]",
		Short:         "Kopi coding agent",
		Args:          cobra.MaximumNArgs(1),
		SilenceErrors: true,
		SilenceUsage:  true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			// Runs for every subcommand before anything starts a child process,
			// so none inherits the token.
			resumeToken = tui.TakeResumeToken()
			return setupLogging(cmd)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(cmd, args, rootFlags{
				printOnly: printOnly, outputFormat: outputFormat, trustRun: trustRun, resumeToken: resumeToken, addDirs: addDirs,
				rules: []policy.Source{
					{Name: "--allowed-tools", Allow: policy.SplitRules(allowed)},
					{Name: "--disallowed-tools", Deny: policy.SplitRules(disallowed)},
				},
				req: app.OpenRequest{ResumeID: resumeID, Continue: cont},
			})
		},
	}
	cmd.PersistentFlags().String("model", "", "model as provider/id (overrides the config file)")
	cmd.PersistentFlags().String("log-level", "warn", "log level: debug, info, warn or error")
	cmd.Flags().BoolVarP(&cont, "continue", "c", false, "continue the most recent session in this directory")
	cmd.Flags().StringVarP(&resumeID, "resume", "r", "", "resume the session with this id")
	cmd.Flags().BoolVarP(&printOnly, "print", "p", false, "print the response to one prompt and exit")
	cmd.Flags().StringVar(&outputFormat, "output-format", "text", "print mode output: text or stream-json; needs --print")
	cmd.Flags().BoolVar(&trustRun, "trust", false, "trust the start directory for this run")
	cmd.PersistentFlags().String("mode", "", "mode sessions start in: plan or execute (overrides the config file)")
	cmd.PersistentFlags().String("effort", "", "reasoning effort: off, minimal, low, medium, high, xhigh or max (overrides the config file)")
	cmd.Flags().StringArrayVar(&allowed, "allowed-tools", nil, "permission rules to allow, comma-separated or repeated, e.g. \"Edit(docs/**)\"")
	cmd.Flags().StringArrayVar(&disallowed, "disallowed-tools", nil, "permission rules to deny, comma-separated or repeated")
	cmd.Flags().StringArrayVar(&addDirs, "add-dir", nil, "directory to add to the workspace, repeatable")
	cmd.MarkFlagsMutuallyExclusive("continue", "resume")
	return cmd
}

// permissionRules builds the rules from each config permission list named by
// the layer that set it, then the flags.
func permissionRules(cwd, home string, tools []tool.Tool, perms config.Permissions, origins map[string]string, flagRules []policy.Source) (*policy.Rules, error) {
	sources := []policy.Source{
		{Name: origins["permissions.allow"], Allow: perms.Allow},
		{Name: origins["permissions.ask"], Ask: perms.Ask},
		{Name: origins["permissions.deny"], Deny: perms.Deny},
	}
	rules, err := policy.NewRules(cwd, home, tool.RuleSpecs(tools), append(sources, flagRules...)...)
	if err != nil {
		return nil, fmt.Errorf("failed to load permission rules: %w", err)
	}
	return rules, nil
}

func setupLogging(cmd *cobra.Command) error {
	level, err := logLevel(cmd)
	if err != nil {
		return err
	}
	stderr := cmd.ErrOrStderr()
	slog.SetDefault(slog.New(tint.NewTextHandler(stderr, &tint.Options{Level: level, NoColor: !isTerminal(stderr)})))
	return nil
}

func logLevel(cmd *cobra.Command) (slog.Level, error) {
	name, err := cmd.Flags().GetString("log-level")
	if err != nil {
		return 0, err
	}
	levels := map[string]slog.Level{"debug": slog.LevelDebug, "info": slog.LevelInfo, "warn": slog.LevelWarn, "error": slog.LevelError}
	level, ok := levels[name]
	if !ok {
		return 0, fmt.Errorf("invalid --log-level %q: want debug, info, warn or error", name)
	}
	return level, nil
}

// logToFile sends slog to path, which must not be stderr while the
// fullscreen UI owns the terminal. The returned func restores the previous
// logger and closes the file.
func logToFile(cmd *cobra.Command, path string) (func(), error) {
	level, err := logLevel(cmd)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("failed to open log file: %w", err)
	}
	prev := slog.Default()
	slog.SetDefault(slog.New(tint.NewTextHandler(f, &tint.Options{Level: level, NoColor: true})))
	return func() {
		slog.SetDefault(prev)
		_ = f.Close()
	}, nil
}

type frontend interface {
	Run(ctx context.Context, interrupts <-chan os.Signal) error
}

func isTerminal(v any) bool {
	f, ok := v.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// resolveConfig layers defaults, the global file and the flags the user set.
func resolveConfig(cmd *cobra.Command, paths config.Paths) (*config.Resolved, pigruntime.Effort, error) {
	global, err := config.GlobalFile(paths.ConfigFile)
	if err != nil {
		return nil, pigruntime.DefaultEffort, err
	}
	flags := map[string]any{}
	for _, name := range []string{"model", "mode", "effort"} {
		if cmd.Flags().Changed(name) {
			v, err := cmd.Flags().GetString(name)
			if err != nil {
				return nil, pigruntime.DefaultEffort, err
			}
			flags[name] = v
		}
	}
	resolved, err := config.Resolve(config.Defaults(), global, config.Map("flags", flags))
	if err != nil {
		return nil, pigruntime.DefaultEffort, err
	}
	effort, err := pigruntime.ParseEffort(resolved.Config.Effort)
	if err != nil {
		return nil, pigruntime.DefaultEffort, fmt.Errorf("failed to use %q in %s: %w", "effort", resolved.Origins["effort"], err)
	}
	return resolved, effort, nil
}

// resumeCommand is the command line the terminal runs to bring Kopi back,
// without the session. It carries the flags that are config layers, since a
// rerun opens the session from config like any other start: --model, --mode and --effort,
// then each --allowed-tools and --disallowed-tools value as typed. The program
// is os.Args[0] when that is a bare name (it survives an upgrade that moves the
// binary) or absolute, else the running executable, since a relative path breaks
// when the terminal starts elsewhere.
func resumeCommand(cmd *cobra.Command) []string {
	program := os.Args[0]
	if filepath.Base(program) != program && !filepath.IsAbs(program) {
		if exe, err := os.Executable(); err == nil {
			program = exe
		}
	}
	args := []string{program}
	for _, name := range []string{"model", "mode", "effort"} {
		if cmd.Flags().Changed(name) {
			if v, err := cmd.Flags().GetString(name); err == nil {
				args = append(args, "--"+name+"="+v)
			}
		}
	}
	for _, name := range []string{"allowed-tools", "disallowed-tools"} {
		if vs, err := cmd.Flags().GetStringArray(name); err == nil {
			for _, v := range vs {
				args = append(args, "--"+name+"="+v)
			}
		}
	}
	return args
}

func openRuntime(ctx context.Context, paths config.Paths, cwd string) (*pigruntime.Runtime, error) {
	return pigruntime.New(ctx, pigruntime.Options{Home: paths.Home, RuntimeDir: paths.RuntimeDir, CWD: cwd})
}

// readPrompt joins piped stdin and the argument, in that order.
func readPrompt(in io.Reader, args []string) (string, error) {
	var parts []string
	if !isTerminal(in) {
		b, err := io.ReadAll(in)
		if err != nil {
			return "", fmt.Errorf("failed to read stdin: %w", err)
		}
		parts = append(parts, string(b))
	}
	parts = append(parts, args...)
	var prompt []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			prompt = append(prompt, p)
		}
	}
	if len(prompt) == 0 {
		return "", errors.New("no prompt: pass one as an argument or pipe it on stdin")
	}
	return strings.Join(prompt, "\n\n"), nil
}

// rootFlags are the root command's flag values that bear on starting a
// session.
type rootFlags struct {
	printOnly, trustRun bool
	outputFormat        string
	resumeToken         string
	rules               []policy.Source
	addDirs             []string
	req                 app.OpenRequest
}

// rootStart is what the root command resolves and assembles, phase by phase,
// before the controller exists; each phase fills its own fields.
type rootStart struct {
	cmd   *cobra.Command
	flags rootFlags

	// resolve
	paths         config.Paths
	resolved      *config.Resolved
	effort        pigruntime.Effort
	mode          policy.Mode
	fullscreen    bool
	prompt        string
	userHome, cwd string

	// decideTrust
	themes          tui.Themes
	canonicalHome   string
	projectSkills   []string
	set             app.ServerSet
	instructions    []instruction.Group
	instructionErrs []error

	// run opens these, with the cleanup each needs
	outputs *tool.Outputs
	ws      *tool.Workspace
	plans   *tool.Plans
	tasks   *tool.Tasks

	// buildTools
	shell, planShell *tool.Shell
	review           *classifier.Classifier
	tools            []tool.Tool
	agents           []subagent.Definition
	rules            *policy.Rules
}

func run(cmd *cobra.Command, args []string, flags rootFlags) error {
	switch flags.outputFormat {
	case "text", "stream-json":
	default:
		return fmt.Errorf("invalid --output-format %q: want text or stream-json", flags.outputFormat)
	}
	if cmd.Flags().Changed("output-format") && !flags.printOnly {
		return errors.New("--output-format needs -p")
	}
	s := &rootStart{cmd: cmd, flags: flags}
	if err := s.resolve(args); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGTERM)
	defer stop()

	if err := s.decideTrust(ctx); err != nil {
		return err
	}
	// From here until the frontend runs, SIGINT does not kill Kopi: stdio
	// servers run in their own process group, so the terminal's SIGINT does not
	// reach them, and the deferred Close must run. It ends startup at Start or
	// Open, and in print mode at the wait for the servers. ctx outlives startup
	// as the runtime's signal.
	startCtx, stopStart := signal.NotifyContext(ctx, os.Interrupt)
	defer stopStart()
	// interrupts is notified only once the frontend is about to run; stopping
	// it is deferred here so the handler outlives the servers' deferred Close.
	interrupts := make(chan os.Signal, 1)
	defer signal.Stop(interrupts)
	// workRunning is set when Close leaves work running; see below.
	var workRunning bool
	s.outputs = tool.NewOutputs(s.paths.OutputsDir)
	s.outputs.Prune(time.Now())
	servers := pigruntime.StartServers(pigruntime.ServerOptions{Servers: s.set.Servers, CWD: s.cwd, Version: kopiVersion(), Outputs: s.outputs})
	// Closed even under running work: stdio servers would outlive the process,
	// and a call they are serving can fail as the process exits anyway.
	defer servers.Close()

	sb, planSB, setDirs, validateDirs, unavailable, err := openSandbox(cmd.Context(), s.resolved.Config.Sandbox, s.cwd, s.userHome, s.paths.Home)
	if err != nil {
		return err
	}

	s.ws, err = tool.NewWorkspace(s.cwd, []string{s.paths.Home})
	if err != nil {
		return err
	}
	defer func() {
		if !workRunning {
			s.ws.Close()
		}
	}()
	s.plans = tool.NewPlans(s.paths.PlansDir)
	s.tasks = tool.NewTasks()
	// Commands run in their own session, so they would otherwise outlive Kopi.
	defer s.tasks.StopAll()
	// c resolves the session model, which the closures read when a call runs.
	var c *app.Controller
	answer := func(ctx context.Context, system, prompt string) (string, error) {
		return c.SideAnswer(ctx, c.SmallModel(), pigruntime.DefaultEffort, pigruntime.PurposeWeb, system, prompt)
	}
	classify := func(ctx context.Context, effort pigruntime.Effort, system, prompt string) (string, error) {
		return c.SideAnswer(ctx, cmp.Or(s.resolved.Config.Classifier.Model, c.Model()), effort, pigruntime.PurposeClassifier, system, prompt)
	}
	if err := s.buildTools(sb, planSB, answer, classify); err != nil {
		return err
	}

	if s.fullscreen {
		restore, err := s.openLog()
		if err != nil {
			return err
		}
		defer restore()
	}
	// Logged only now so that in fullscreen it goes to the log file.
	if unavailable != nil {
		slog.Warn("sandbox is unavailable; Bash runs without it and needs approval or an allow rule", "err", unavailable)
	}
	// rt opens only once the rules are checked, so a bad rule creates nothing;
	// WebFetch's calls come after that.
	rt, err := openRuntime(ctx, s.paths, s.cwd)
	if err != nil {
		return err
	}
	defer func() {
		if !workRunning {
			rt.Close()
		}
	}()
	if err := s.checkModelKeys(ctx, startCtx, rt); err != nil {
		return s.startupError(startCtx, err)
	}
	c = app.NewController(rt, s.buildConfig(rt, servers, setDirs, validateDirs))
	f := s.newFrontend(c)
	if err := s.begin(ctx, startCtx, rt, c); err != nil {
		return s.startupError(startCtx, err)
	}
	rt.StartModelListRefresh()
	// SIGINT is a channel rather than part of the context because it must
	// keep firing: each one interrupts the running turn, and only one at
	// idle exits. It is registered before stopStart so SIGINT never reverts to
	// the default exit in between.
	signal.Notify(interrupts, os.Interrupt)
	stopStart()
	runErr := f.Run(ctx, interrupts)

	// Close must not inherit SIGTERM's cancellation; it bounds itself by
	// JoinTimeout.
	closeErr := c.Close(context.WithoutCancel(ctx))
	if errors.Is(closeErr, pigruntime.ErrJoinTimeout) {
		// Close left the session open under work that is still running, so
		// the runtime and workspace stay open too rather than being pulled
		// from under it; the process exits right after. The MCP servers are
		// closed regardless.
		workRunning = true
		closeErr = fmt.Errorf("running work did not stop before exit: %w", closeErr)
	}
	return errors.Join(runErr, closeErr)
}

// startupError keeps an interruption consistent even when a model or session
// check fails before print mode gets to wait for the servers.
func (s *rootStart) startupError(ctx context.Context, err error) error {
	if cause := ctx.Err(); cause != nil && !s.fullscreen && len(s.set.Servers) > 0 && !errors.Is(err, app.ErrStartupInterrupted) {
		return fmt.Errorf("%w: %w", app.ErrStartupInterrupted, cause)
	}
	return err
}

// resolve reads the paths, the config and the flags, and decides the
// interface and the prompt.
func (s *rootStart) resolve(args []string) error {
	var err error
	s.paths, err = config.ResolvePaths()
	if err != nil {
		return err
	}
	s.resolved, s.effort, err = resolveConfig(s.cmd, s.paths)
	if err != nil {
		return err
	}
	s.mode, err = policy.ParseMode(s.resolved.Config.Mode)
	if err != nil {
		return err
	}
	s.fullscreen = !s.flags.printOnly && isTerminal(s.cmd.InOrStdin()) && isTerminal(s.cmd.OutOrStdout())
	if s.fullscreen {
		if len(args) > 0 {
			return fmt.Errorf("unexpected argument %q: pass -p to print the response to a prompt", args[0])
		}
	} else if s.prompt, err = readPrompt(s.cmd.InOrStdin(), args); err != nil {
		return err
	}
	s.userHome, err = os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to resolve home directory: %w", err)
	}
	s.cwd, err = os.Getwd()
	if err != nil {
		return fmt.Errorf("failed to resolve working directory: %w", err)
	}
	return nil
}

// decideTrust loads the themes, decides whether the start directory is
// trusted, asking in fullscreen, and loads the instruction files.
func (s *rootStart) decideTrust(ctx context.Context) error {
	var err error
	s.themes, err = tui.LoadThemes(s.paths.ThemeDir, s.resolved.Config.Theme.Dark, s.resolved.Config.Theme.Light)
	if err != nil {
		return fmt.Errorf("failed to use \"theme\" in %s: %w", s.paths.ConfigFile, err)
	}
	var ask app.AskTrust
	if s.fullscreen {
		ask = func(req app.TrustRequest) (app.TrustChoice, error) {
			askCtx, stopAsk := signal.NotifyContext(ctx, os.Interrupt)
			defer stopAsk()
			return tui.AskTrust(askCtx, s.cmd.InOrStdin(), s.cmd.OutOrStdout(), tui.Options{Keys: s.resolved.Config.Keys, Themes: s.themes}, req)
		}
	}
	// The instruction walk runs on the path trust is decided on.
	instructionDir, err := trust.Canonical(s.cwd)
	if err != nil {
		return err
	}
	projectInstructions := instruction.Find(instructionDir, s.resolved.Config.InstructionFallbacks)
	s.canonicalHome, err = trust.Canonical(s.userHome)
	if err != nil {
		return err
	}
	s.projectSkills = app.ProjectSkills(instructionDir, s.canonicalHome)
	s.set, err = app.ResolveServers(s.resolved.Config.MCPServers, s.paths.TrustFile, s.cwd, s.userHome, projectInstructions, s.projectSkills, ask, s.flags.trustRun)
	if errors.Is(err, app.ErrSavedUntrusted) {
		return fmt.Errorf("failed to use --trust: %w", err)
	}
	if err != nil {
		return err
	}
	if s.set.Undecided {
		var parts []string
		if len(s.set.Untrusted) > 0 {
			parts = append(parts, "the MCP servers in its "+policy.ProjectMCPFile)
		}
		if len(projectInstructions) > 0 {
			parts = append(parts, "its instruction files")
		}
		if len(s.projectSkills) > 0 {
			parts = append(parts, "its skills")
		}
		if len(parts) > 0 {
			slog.Warn("this folder is not trusted, so " + skippedList(parts) + " skipped; run kopi here in a terminal to be asked whether to trust it, or pass --trust to trust it for this run")
		}
	}
	s.instructions, s.instructionErrs = instruction.Load(s.paths.InstructionFile, []instruction.Root{{Dir: instructionDir, Trusted: s.set.Trusted}}, s.resolved.Config.InstructionFallbacks)
	return nil
}

// buildTools makes the classifier, the root session's tools, the agent
// definitions they name and the rules over all of them. answer serves WebFetch
// and classify the classifier, each when a call runs.
func (s *rootStart) buildTools(sb, planSB *sandbox.Sandbox, answer func(ctx context.Context, system, prompt string) (string, error), classify func(ctx context.Context, effort pigruntime.Effort, system, prompt string) (string, error)) error {
	cfg := s.resolved.Config
	if cfg.Classifier.Enabled {
		stage := func(effort pigruntime.Effort) classifier.Answer {
			return func(ctx context.Context, system, prompt string) (string, error) {
				return classify(ctx, effort, system, prompt)
			}
		}
		s.review = classifier.New(stage(pigruntime.LowestEffort), stage(pigruntime.MediumEffort), cfg.Classifier.Instructions, sandbox.Expand(cfg.Sandbox.DenyRead, s.cwd, s.userHome))
	}
	// s.rules is set below; the search tools consult it only when they run.
	hidden := func(name string, root, t policy.Target) bool { return s.rules.Hides(name, root, t) }
	s.shell, s.planShell = tool.NewShell(s.cwd, sb).WithOutputs(s.outputs), tool.NewShell(s.cwd, planSB).WithOutputs(s.outputs)
	s.tools = tool.RootTools(tool.RootOptions{
		Workspace: s.ws, Plans: s.plans, Outputs: s.outputs, Hidden: hidden, Shell: s.shell, PlanShell: s.planShell, Tasks: s.tasks,
		AllowUnsandboxed: cfg.Sandbox.AllowUnsandboxed, Wake: s.fullscreen, UserAgent: "Kopi/" + kopiVersion(), Answer: answer,
	})
	var err error
	s.agents, err = subagent.Load(s.paths.AgentsDir, tool.SubagentToolNames(s.tools))
	if err != nil {
		return err
	}
	s.rules, err = permissionRules(s.cwd, s.userHome, s.tools, cfg.Permissions, s.resolved.Origins, s.flags.rules)
	return err
}

// openLog sends the log to Kopi's log file, which the fullscreen UI needs
// since it owns the terminal.
func (s *rootStart) openLog() (restore func(), err error) {
	if err := os.MkdirAll(s.paths.Home, 0o700); err != nil {
		return nil, fmt.Errorf("failed to create kopi home: %w", err)
	}
	return logToFile(s.cmd, s.paths.LogFile)
}

// checkModelKeys words the first model setting that fails its start check.
func (s *rootStart) checkModelKeys(ctx, startCtx context.Context, rt *pigruntime.Runtime) error {
	cfg := s.resolved.Config
	err := app.CheckModelKeys(startCtx, app.ModelKeys{
		Check: rt, Unattended: !s.fullscreen, Model: cfg.Model, SmallModel: cfg.SmallModel, WorkflowModel: cfg.Workflows.Model,
		ClassifierModel: cfg.Classifier.Model, ClassifierOn: cfg.Classifier.Enabled, Rules: s.rules, Agents: s.agents, Origins: s.resolved.Origins,
	})
	var keyErr *app.ModelKeyError
	if !errors.As(err, &keyErr) {
		return err
	}
	if keyErr.Effort {
		return fmt.Errorf("failed to use effort in %s: %w", keyErr.Path, keyErr.Err)
	}
	err = keyErr.Err
	switch {
	case errors.Is(err, pigruntime.ErrNoCredential):
		providers, listErr := rt.Providers(ctx)
		if listErr != nil {
			err = errors.Join(err, listErr)
		} else {
			err = diagnose(err, keyErr.Ref, keyErr.Origin, s.paths, app.OpenRequest{}, providers)
		}
	case errors.Is(err, pigruntime.ErrUnknownModel):
		err = unknownModelError(err, keyErr.Ref, "", s.paths)
	}
	if keyErr.Path != "" {
		return fmt.Errorf("failed to use the model in %s: %w", keyErr.Path, err)
	}
	return fmt.Errorf("failed to use %q in %s: %w", keyErr.Key, s.paths.ConfigFile, err)
}

// buildConfig loads the skills and assembles the controller's Config.
func (s *rootStart) buildConfig(rt *pigruntime.Runtime, servers *pigruntime.Servers, setDirs, validateDirs func(dirs []string) error) app.Config {
	cfg := s.resolved.Config
	var skillDirs []string
	if s.set.Trusted {
		skillDirs = s.projectSkills
	}
	skillDirs = append(skillDirs, s.paths.SkillsDir, filepath.Join(s.userHome, ".agents", "skills"))
	skills, skillErrs := rt.Skills(skillDirs)
	tools := s.tools
	if len(skills) > 0 {
		tools = append(tools, tool.NewSkill(skills, s.paths.Home))
	}
	// Only the fullscreen interface has a human to answer approvals.
	out := app.Config{
		Model: cfg.Model, SmallModel: cfg.SmallModel, Workspace: s.cwd, Tools: tools, JoinTimeout: joinTimeout, Rules: s.rules, Unattended: !s.fullscreen, Mode: s.mode, Effort: s.effort, Files: s.ws,
		SandboxDirs: setDirs, ValidateSandboxDirs: validateDirs, TrustFile: s.paths.TrustFile, Home: tool.Dir{Given: s.userHome, Real: s.canonicalHome}, InstructionFallbacks: cfg.InstructionFallbacks,
		Errors: slices.Concat(s.set.Errs, s.instructionErrs, skillErrs), Instructions: s.instructions, Trusted: s.set.Trusted, Tasks: s.tasks, Wake: s.fullscreen, Classifier: s.review, Outputs: s.outputs,
		Skills: skills, SkillPrefix: cfg.Skills.Prefix,
		WorkflowModel: cfg.Workflows.Model, MaxWorkflows: cfg.Workflows.MaxWorkflows, MaxAgents: cfg.Workflows.MaxAgents,
		Title: s.fullscreen && cfg.Terminal.Title,
	}
	// Naming a plan limit segment in the layout makes Kopi read the plan limits on activity; /usage reads them too, on its own.
	out.Limits = s.fullscreen && slices.ContainsFunc(config.SegmentNames(cfg.StatusLine.Left, cfg.StatusLine.Right), func(name string) bool {
		return slices.Contains(config.LimitSegments, name)
	})
	// Print mode has no plan approval, so its session has no plan file.
	if s.fullscreen {
		out.Plans = s.plans
		out.UserShell = tool.NewShell(s.cwd, nil).WithOutputs(s.outputs)
	}
	out.Agents = s.agents
	out.AgentTools = tool.AgentTools(tools, s.ws, s.outputs, s.shell, s.planShell, cfg.Sandbox.AllowUnsandboxed)
	if len(s.set.Servers) > 0 {
		out.Servers = servers
	}
	// Only the fullscreen interface records prompts.
	if s.fullscreen {
		store, err := history.Open(s.paths.HistoryFile, s.cwd, historyLimit)
		if err != nil {
			slog.Warn("failed to open prompt history", "err", err)
		}
		out.History = store
	}
	return out
}

func (s *rootStart) newFrontend(c *app.Controller) frontend {
	if !s.fullscreen {
		return headless.New(c, s.prompt, s.cmd.OutOrStdout(), s.flags.outputFormat == "stream-json", kopiVersion())
	}
	// Created before Start so the TUI shows the events Start emits.
	return tui.New(c, s.cmd.InOrStdin(), s.cmd.OutOrStdout(), tui.Options{
		Version:       kopiVersion(),
		Keys:          s.resolved.Config.Keys,
		StatusLine:    s.resolved.Config.StatusLine,
		Trusted:       s.set.Trusted,
		Rows:          s.resolved.Config.Rows,
		ImageDir:      s.paths.ImageDir,
		Themes:        s.themes,
		Terminal:      s.resolved.Config.Terminal,
		ResumeCommand: resumeCommand(s.cmd),
		ResumeToken:   s.flags.resumeToken,
	})
}

// begin adds the directories and opens the first session, starting the
// fullscreen interface's or running print mode's open.
func (s *rootStart) begin(ctx, startCtx context.Context, rt *pigruntime.Runtime, c *app.Controller) error {
	// After the frontend subscribes, so a trust question reaches it, and before
	// the first session opens, so its first prompt carries the directories.
	if err := c.AddDirs(s.flags.addDirs); err != nil {
		return fmt.Errorf("failed to use --add-dir: %w", err)
	}
	var err error
	if s.fullscreen {
		err = c.Start(startCtx, s.flags.req)
	} else {
		// The headless frontend shows no notices or errors; startup's all
		// arrive during Open.
		unsubscribe := c.Subscribe(func(ev event.Event) {
			switch ev := ev.(type) {
			case event.Notice:
				slog.Warn(printable(ev.Text, "    "))
			case event.Error:
				slog.Warn(printable(ev.Err.Error(), "    "))
			}
		})
		err = c.Open(startCtx, s.flags.req)
		unsubscribe()
	}
	if err == nil {
		return nil
	}
	var providers []pigruntime.Provider
	var listErr error
	if errors.Is(err, pigruntime.ErrNoCredential) {
		providers, listErr = rt.Providers(ctx)
	}
	if listErr != nil {
		return errors.Join(err, listErr)
	}
	return diagnose(err, c.Model(), s.resolved.Origins["model"], s.paths, s.flags.req, providers)
}

// skippedList joins parts as "A are", "A and B are" or "A, B and C are"; each
// part is plural.
func skippedList(parts []string) string {
	if len(parts) == 1 {
		return parts[0] + " are"
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1] + " are"
}

// waitServers waits for every server to settle; it fails when ctx ends first,
// so that startup stops rather than going on without the servers.
func waitServers(ctx context.Context, servers *pigruntime.Servers) ([]pigruntime.ServerStatus, error) {
	statuses := servers.Wait(ctx)
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w: %w", app.ErrStartupInterrupted, err)
	}
	return statuses, nil
}

// openSandbox returns the sandboxes Bash runs under in execute and in plan
// mode, both or neither; neither when sandbox.enabled is false. With enabled
// unset, a machine without a usable sandbox is not an error: the sandboxes
// are nil and unavailable says why. Both callbacks are nil without the
// sandboxes.
func openSandbox(ctx context.Context, cfg config.Sandbox, cwd, userHome, kopiHome string) (sb, plan *sandbox.Sandbox, setDirs, validateDirs func(dirs []string) error, unavailable, err error) {
	if cfg.Enabled != nil && !*cfg.Enabled {
		return nil, nil, nil, nil, nil, nil
	}
	var proxy *sandbox.Proxy
	if len(cfg.AllowDomains) > 0 {
		exe, err := os.Executable()
		if err != nil {
			return nil, nil, nil, nil, nil, fmt.Errorf("failed to start the sandbox: failed to find the kopi binary: %w", err)
		}
		if proxy, err = sandbox.NewProxy(cfg.AllowDomains, cfg.DenyDomains, []string{exe, "sandbox-listen", "--"}); err != nil {
			return nil, nil, nil, nil, nil, fmt.Errorf("failed to start the sandbox: %w", err)
		}
	}
	w := sandbox.Workspace{CWD: cwd, UserHome: userHome, KopiHome: kopiHome, AllowWrite: cfg.AllowWrite, DenyRead: cfg.DenyRead, Network: cfg.Network, LocalBinding: cfg.AllowLocalBinding, Proxy: proxy}
	sb, plan, setDirs, validateDirs, err = sandbox.OpenWorkspace(ctx, w)
	switch {
	case cfg.Enabled == nil && errors.Is(err, sandbox.ErrUnavailable):
		return nil, nil, nil, nil, err, nil
	case err != nil:
		return nil, nil, nil, nil, nil, fmt.Errorf("failed to start the sandbox: %w", err)
	}
	return sb, plan, setDirs, validateDirs, nil, nil
}

// unknownModelError is the advice for an unknown model; where, when set, names
// the setting to check before declaring the model.
func unknownModelError(err error, model, where string, paths config.Paths) error {
	check := ""
	if where != "" {
		check = "check " + where + ", or "
	}
	refresh := ""
	if listErr := (*pigruntime.ModelListError)(nil); errors.As(err, &listErr) {
		refresh = fmt.Sprintf("%v (%v); ", pigruntime.ErrModelListUnavailable, listErr.Err)
	}
	return fmt.Errorf("unknown model %q: %s%sdeclare the model in %s", model, refresh, check, filepath.Join(paths.RuntimeDir, "models.json"))
}

// diagnose turns the open failures a user can fix into Kopi's own advice.
func diagnose(err error, model, origin string, paths config.Paths, req app.OpenRequest, providers []pigruntime.Provider) error {
	switch {
	case errors.Is(err, pigruntime.ErrNoCredential) && model == "":
		return errors.New("no credential for any provider: run \"kopi login\" to list the providers that offer login, or set a provider's API key in the environment")
	case errors.Is(err, pigruntime.ErrNoCredential):
		id, _, _ := config.ParseModelRef(model)
		i := slices.IndexFunc(providers, func(p pigruntime.Provider) bool { return p.ID == id })
		switch {
		case i >= 0 && providers[i].APIKey:
			// PiG has no public accessor naming a provider's API-key variable.
			return fmt.Errorf("no credential for provider %q: run \"kopi login %s\" or set its API key in the environment", id, id)
		case i >= 0 && providers[i].SignIn != "":
			return fmt.Errorf("no credential for provider %q: run \"kopi login %s\"", id, id)
		}
		return fmt.Errorf("no credential for provider %q: supply its credential in the environment", id)
	case errors.Is(err, pigruntime.ErrUnknownModel):
		where := "--model"
		if origin != "flags" {
			where = fmt.Sprintf("\"model\" in %s", paths.ConfigFile)
		}
		return unknownModelError(err, model, where, paths)
	case errors.Is(err, pigruntime.ErrSessionNotFound) && req.Continue:
		return errors.New("no session to continue in this directory: start without --continue")
	case errors.Is(err, pigruntime.ErrSessionNotFound):
		return fmt.Errorf("no session %q in this directory: start kopi and run /resume to list sessions", req.ResumeID)
	}
	return err
}
