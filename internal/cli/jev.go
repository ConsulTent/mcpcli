package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
	"github.com/ConsulTent/mcpcli/internal/auth"
	"github.com/ConsulTent/mcpcli/internal/connection"
	"github.com/ConsulTent/mcpcli/internal/format"
	"github.com/ConsulTent/mcpcli/internal/jev"
	"github.com/ConsulTent/mcpcli/internal/trace"
	"github.com/ConsulTent/mcpcli/internal/ui"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
)

// newJevCommand builds the "jev" group: typed judgment questions against a
// Jev MCP server, flavor-agnostically. The canonical primitives are TypeSafe's
// (noul/choice/score); adapters map them onto whichever of the known flavors
// the server speaks.
func newJevCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "jev",
		Short: "Ask Jev judgment questions (noul, choice, score, verify, screen, gate)",
		// Runnable (printing help, exactly what cobra does for a bare group)
		// so the root's PersistentPreRunE runs here too — notably its
		// --interactive check, which must reject "-i jev" instead of
		// silently printing help.
		RunE: func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newJevAskCommand(), newJevScreenCommand(), newJevVerifyCommand(), newJevGateCommand(), newJevCheckCommand())
	return cmd
}

// --in-file key sets: the named text slots each jev command accepts (the
// bare form replaces the command's positional on ask and screen).
var (
	jevAskInFileKeys    = map[string]struct{}{"context": {}, "evidence": {}, "priorities": {}}
	jevScreenInFileKeys = map[string]struct{}{"purpose": {}}
	jevVerifyInFileKeys = map[string]struct{}{"claim": {}, "evidence": {}}
)

// inFileArgs adapts the delegating Args validator shared by jev ask and
// screen: without --in-file the positional is required exactly as before
// (cobra's own message, by delegation); with it, the positional becomes
// optional (the file replaces it).
func inFileArgs(hasInFiles func() bool) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if hasInFiles() {
			return cobra.MaximumNArgs(1)(cmd, args)
		}
		return cobra.ExactArgs(1)(cmd, args)
	}
}

// newJevAskCommand builds "jev ask QUESTION": one typed question whose
// primitive is inferred from the flags — --opt asks a choice, --levels a
// score, anything else a noul. Prefix the question with "--" when it begins
// with a dash (jev ask -- -why?). --in-file PATH replaces the QUESTION
// positional with a file's content (--in-file KEY=PATH fills context=,
// evidence=, priorities=); explicit flags win over files.
func newJevAskCommand() *cobra.Command {
	var (
		opts       []string
		levelsRaw  string
		contextS   string
		evidence   []string
		priorities string
		threshold  float64
		inFiles    []string
	)
	cmd := &cobra.Command{
		Use:   "ask [QUESTION]",
		Short: "Ask one typed judgment question",
		Long: `Ask one typed judgment question; the primitive is inferred from the flags:
--opt asks a choice (repeatable, ordered), --levels a score (comma-separated
ordered levels), and neither asks a noul (the probability the question is
true). Prefix the question with "--" when it begins with a dash.

--in-file [KEY=]PATH reads text inputs from files (repeatable, "-" for
stdin read once per invocation, 8 MiB cap, must be UTF-8): a bare PATH
replaces the QUESTION positional (mutually exclusive with it), while
context=, evidence= and priorities= fill those slots — an explicit flag
beats the file, evidence files append after --evidence values. File
contents are raw strings, never JSON-decoded.`,
		Args: inFileArgs(func() bool { return len(inFiles) > 0 }),
		RunE: func(cmd *cobra.Command, args []string) error {
			flags := cmd.Flags()
			// Flag-shape checks first, before anything that reads input.
			if flags.Changed("opt") && flags.Changed("levels") {
				return errors.New("--levels and --opt are mutually exclusive")
			}
			question := ""
			if len(args) > 0 {
				question = strings.TrimSpace(args[0])
			}
			var inVals []inFileValue
			if len(inFiles) > 0 {
				specs, err := parseInFiles(inFiles, jevAskInFileKeys, true)
				if err != nil {
					return err
				}
				primary, vals, err := applyInFiles(specs, nil, cmd.ErrOrStderr())
				if err != nil {
					return err
				}
				if primary != "" && len(args) > 0 {
					return errors.New("QUESTION and --in-file are mutually exclusive")
				}
				if question == "" {
					question = primary // raw file content: no trimming
				}
				inVals = vals
			}
			if strings.TrimSpace(question) == "" {
				return errors.New("ask requires a non-empty QUESTION (positional or --in-file)")
			}
			opts, err := cleanLabels(opts)
			if err != nil {
				return err
			}
			var levels []string
			if levelsRaw != "" {
				levels, err = splitLevels(levelsRaw)
				if err != nil {
					return err
				}
			}
			if flags.Changed("threshold") && (math.IsNaN(threshold) || threshold < 0 || threshold > 1) {
				return fmt.Errorf("invalid --threshold %v: expected a number between 0 and 1", threshold)
			}
			contextV := contextS
			if contextV == "" {
				contextV = lastInFile(inVals, "context")
			}
			prioritiesV := priorities
			if prioritiesV == "" {
				prioritiesV = lastInFile(inVals, "priorities")
			}

			op := jev.OpKindNoul
			if len(opts) > 0 {
				op = jev.OpKindChoice
			} else if len(levels) > 0 {
				op = jev.OpKindScore
			}
			q := jev.Question{
				Text:       question,
				Context:    contextV,
				Evidence:   slices.Concat(evidence, inFileValues(inVals, "evidence")),
				Priorities: prioritiesV,
				Options:    opts,
				Levels:     levels,
			}
			if flags.Changed("threshold") {
				q.Threshold, q.HasThreshold = threshold, true
			}
			return runJevTargeted(cmd.Context(), FlagsFrom(cmd), cmd.OutOrStdout(), cmd.ErrOrStderr(), op, q, askSetFlags(cmd))
		},
	}
	cmd.Flags().StringArrayVar(&opts, "opt", nil, "choice option label (repeatable, ordered; at least 2)")
	cmd.Flags().StringVar(&levelsRaw, "levels", "", "score levels as comma-separated ordered descriptions (e.g. \"routine,incident\")")
	cmd.Flags().StringVar(&contextS, "context", "", "shared context or state for the question")
	cmd.Flags().StringArrayVar(&evidence, "evidence", nil, "evidence text (repeatable)")
	cmd.Flags().StringVar(&priorities, "priorities", "", "priorities for a choice (jkudish flavor)")
	cmd.Flags().Float64Var(&threshold, "threshold", 0, "confidence/auto-accept threshold between 0 and 1")
	cmd.Flags().StringArrayVar(&inFiles, "in-file", nil, `text input from FILE: bare PATH replaces QUESTION, or KEY=PATH for context=/evidence=/priorities= (repeatable, "-" for stdin read once; raw string; 8 MiB cap)`)
	return cmd
}

// newJevScreenCommand builds "jev screen TEXT": prompt-injection screening of
// one text (jkudish flavor). Advisory only — the recommendation never grants
// anything. --in-file PATH replaces the TEXT positional with a file's content
// (--in-file purpose=PATH fills the purpose); an explicit --purpose wins.
func newJevScreenCommand() *cobra.Command {
	var (
		purpose string
		inFiles []string
	)
	cmd := &cobra.Command{
		Use:   "screen [TEXT]",
		Short: "Screen one text for prompt injection",
		Long: `Screen one text for prompt injection (jkudish flavor only). The result is
advisory: an action of pass, review, block or skip, never a permission.

--in-file [KEY=]PATH reads text from a file ("-" for stdin read once per
invocation, 8 MiB cap, must be UTF-8): a bare PATH replaces the TEXT
positional (mutually exclusive with it), purpose= fills the purpose —
an explicit --purpose flag beats the file. Contents are raw strings,
never JSON-decoded.`,
		Args: inFileArgs(func() bool { return len(inFiles) > 0 }),
		RunE: func(cmd *cobra.Command, args []string) error {
			text := ""
			if len(args) > 0 {
				text = strings.TrimSpace(args[0])
			}
			var inVals []inFileValue
			if len(inFiles) > 0 {
				specs, err := parseInFiles(inFiles, jevScreenInFileKeys, true)
				if err != nil {
					return err
				}
				primary, vals, err := applyInFiles(specs, nil, cmd.ErrOrStderr())
				if err != nil {
					return err
				}
				if primary != "" && len(args) > 0 {
					return errors.New("TEXT and --in-file are mutually exclusive")
				}
				if text == "" {
					text = primary // raw file content: no trimming
				}
				inVals = vals
			}
			if strings.TrimSpace(text) == "" {
				return errors.New("screen requires a non-empty TEXT (positional or --in-file)")
			}
			purposeV := purpose
			if purposeV == "" {
				purposeV = lastInFile(inVals, "purpose")
			}
			return runJevTargeted(cmd.Context(), FlagsFrom(cmd), cmd.OutOrStdout(), cmd.ErrOrStderr(), jev.OpKindScreen, jev.Question{Text: text, Purpose: purposeV}, nil)
		},
	}
	cmd.Flags().StringVar(&purpose, "purpose", "", "what the text will be used for")
	cmd.Flags().StringArrayVar(&inFiles, "in-file", nil, `text input from FILE: bare PATH replaces TEXT, or purpose=PATH ("-" for stdin read once; raw string; 8 MiB cap)`)
	return cmd
}

// newJevVerifyCommand builds "jev verify": claims checked against evidence
// (jkudish flavor), one verdict per claim. --in-file claim=PATH and
// evidence=PATH add file contents to those slots (repeatable; file values
// append after the flag values).
func newJevVerifyCommand() *cobra.Command {
	var (
		claims    []string
		evidence  []string
		threshold float64
		inFiles   []string
	)
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Verify claims against evidence",
		Long: `Verify claims against evidence (jkudish flavor only). Each --claim is
checked against every --evidence text; the result carries one verdict per
claim (verified, contradicted, unsupported or unknown) with its confidence.

--in-file claim=PATH and --in-file evidence=PATH read those texts from
files (repeatable, "-" for stdin read once per invocation, 8 MiB cap,
must be UTF-8; raw strings, never JSON-decoded); file values append after
the flag values. verify has no positional, so a bare --in-file PATH is
an error here.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			var inVals []inFileValue
			if len(inFiles) > 0 {
				specs, err := parseInFiles(inFiles, jevVerifyInFileKeys, false)
				if err != nil {
					return err
				}
				_, inVals, err = applyInFiles(specs, nil, cmd.ErrOrStderr())
				if err != nil {
					return err
				}
			}
			claimsAll := slices.Concat(claims, inFileValues(inVals, "claim"))
			evidenceAll := slices.Concat(evidence, inFileValues(inVals, "evidence"))
			if len(claimsAll) == 0 {
				return errors.New("verify requires at least one --claim (or --in-file claim=…)")
			}
			if len(evidenceAll) == 0 {
				return errors.New("verify requires at least one --evidence (or --in-file evidence=…)")
			}
			q := jev.Question{Claims: claimsAll, Evidence: evidenceAll}
			if cmd.Flags().Changed("threshold") {
				if threshold < 0 || threshold > 1 || math.IsNaN(threshold) {
					return fmt.Errorf("invalid --threshold %v: expected a number between 0 and 1", threshold)
				}
				q.Threshold, q.HasThreshold = threshold, true
			}
			return runJevTargeted(cmd.Context(), FlagsFrom(cmd), cmd.OutOrStdout(), cmd.ErrOrStderr(), jev.OpKindVerify, q, nil)
		},
	}
	cmd.Flags().StringArrayVar(&claims, "claim", nil, "claim text (repeatable, at least one)")
	cmd.Flags().StringArrayVar(&evidence, "evidence", nil, "evidence text (repeatable, at least one)")
	cmd.Flags().Float64Var(&threshold, "threshold", 0, "auto-accept threshold between 0 and 1")
	cmd.Flags().StringArrayVar(&inFiles, "in-file", nil, `text input from FILE as claim=PATH or evidence=PATH (repeatable, appends after the flags; "-" for stdin read once; raw string; 8 MiB cap)`)
	return cmd
}

// newJevGateCommand builds "jev gate NAME": the jev-use PreToolUse check on
// one tool call. --input is inline JSON or "-" for stdin; the gate can deny
// or ask, never grant — its decision is advisory output.
func newJevGateCommand() *cobra.Command {
	var (
		input string
		state string
	)
	cmd := &cobra.Command{
		Use:   "gate NAME",
		Short: "Run the PreToolUse risk check on one tool call",
		Long: `Run the jev-use PreToolUse risk check on one tool call: NAME is the tool,
--input its arguments as inline JSON ("-" reads stdin), --state optional
surrounding state. The gate can deny or escalate (ask), never grant: treat
the decision as advice in your own permission flow.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := strings.TrimSpace(args[0])
			if name == "" {
				return errors.New("gate requires a non-empty NAME")
			}
			if strings.TrimSpace(input) == "" {
				return errors.New("gate requires --input")
			}
			// Parse before connecting, so malformed input fails fast — and
			// only this flag may read stdin.
			gateInput, err := parseGateInput(input)
			if err != nil {
				return err
			}
			return runJevTargeted(cmd.Context(), FlagsFrom(cmd), cmd.OutOrStdout(), cmd.ErrOrStderr(), jev.OpKindGate, jev.Question{Tool: name, Input: gateInput, State: state}, nil)
		},
	}
	cmd.Flags().StringVar(&input, "input", "", `tool arguments as inline JSON ("-" for stdin)`)
	cmd.Flags().StringVar(&state, "state", "", "surrounding state for the check")
	return cmd
}

// Battery row statuses (the --json wire contract; the summary counts share
// these names, with "errors" as the count noun). authSkipMode/authFailMode
// are the --probe-on-auth-error values.
const (
	probeOK       = "ok"
	probeEscalate = "escalate"
	probeSkipped  = "skipped"
	probeAuthSkip = "auth_skipped"
	probeError    = "error"
	authSkipMode  = "skip"
	authFailMode  = "fail"
)

// newJevCheckCommand builds "jev check": detect the flavor from the tool
// inventory and, with --probe, run the self-test battery — one minimal
// read-only call per available tool. Auth errors from a dead provider key
// fail the run by default; --probe-on-auth-error skip aborts the battery,
// marks the rest skipped, and exits 0 (the CI posture: an unpaid bill is not
// a red build). Like compat, check honors the standard --auth flags for its
// connection.
func newJevCheckCommand() *cobra.Command {
	var (
		probe  bool
		onAuth string
	)
	cmd := &cobra.Command{
		Use:   "check",
		Short: "Detect the Jev flavor and self-test it",
		Long: `Detect which Jev flavor the server speaks from its tool inventory and
print the support matrix (which question primitives map to which tools).
With --probe, run the self-test battery: one minimal read-only call per
available tool, each under its own --timeout window. Escalated and
fail-closed verdicts are data (exit 0); a tool error fails (exit 1) unless
--probe-on-auth-error skip is set, in which case the first provider
auth/billing error aborts the battery, marks the remaining probes skipped,
warns on stderr, and exits 0. The auth classification is a text heuristic:
only recognized auth-class errors are skipped, anything else still fails.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			f := FlagsFrom(cmd)
			if f == nil {
				return errors.New("global flags unavailable: command must be built by NewRootCommand")
			}
			if onAuth != authSkipMode && onAuth != authFailMode {
				return fmt.Errorf("invalid --probe-on-auth-error %q: expected skip or fail", onAuth)
			}
			if cmd.Flags().Changed("probe-on-auth-error") && !probe {
				return errors.New("--probe-on-auth-error only applies to jev check --probe")
			}
			if err := (&connection.Options{Command: f.Command, URL: f.URL}).Validate(); err != nil {
				return err
			}
			target := f.URL
			if target == "" {
				target = f.Command
			}

			var res checkResult
			err := ui.RunWithSpinner(cmd.Context(), "checking Jev on "+target, func(ctx context.Context) error {
				var workErr error
				res, workErr = runJevCheck(ctx, f, probe, onAuth == authSkipMode, cmd)
				return workErr
			})
			if err != nil && res.Flavor == "" && res.Error == "" {
				// Connect or list failure: nothing to report beyond the error.
				return err
			}
			// Doc-before-exit: the report always reaches stdout, whatever the
			// battery found — the --json consumer's `tee | jq` never sees an
			// empty document.
			out := cmd.OutOrStdout()
			if ui.Current == ui.JSON {
				if err := format.EmitJSON(out, res); err != nil {
					return err
				}
			} else if err := writeJevCheckReport(out, res); err != nil {
				return err
			}
			if res.errAfterReport != "" {
				return errors.New(res.errAfterReport)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&probe, "probe", false, "run the self-test battery (one minimal call per available tool)")
	cmd.Flags().StringVar(&onAuth, "probe-on-auth-error", authFailMode, `on a provider auth/billing error: "fail" (default) or "skip"`)
	return cmd
}

// jevResultJSON is the one-document --json shape of ask/verify/screen/gate:
// the canonical verdicts regardless of flavor, with an error field only when
// the tool itself failed (the document still prints, then the command exits
// on format.ErrToolError).
type jevResultJSON struct {
	Flavor    string        `json:"flavor"`
	Tool      string        `json:"tool"`
	Verdicts  []jev.Verdict `json:"verdicts"`
	Escalated bool          `json:"escalated,omitempty"`
	Error     string        `json:"error,omitempty"`
}

// opRowJSON is one support-matrix row: how (or how not) a primitive maps.
type opRowJSON struct {
	Op   string `json:"op"`
	Via  string `json:"via,omitempty"`
	OK   bool   `json:"ok"`
	Note string `json:"note,omitempty"`
}

// probeRowJSON is one battery row. Status is one of
// ok|escalate|skipped|auth_skipped|error.
type probeRowJSON struct {
	Tool   string `json:"tool"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// checkSummary counts the battery rows; the five counts always sum to the
// number of rows (asserted in tests and by the CI lane's jq).
type checkSummary struct {
	OK          int `json:"ok"`
	Escalate    int `json:"escalate"`
	Skipped     int `json:"skipped"`
	AuthSkipped int `json:"auth_skipped"`
	Errors      int `json:"errors"`
}

// checkResult is the --json shape of jev check. Flavor is empty when no
// known flavor was detected; Error then carries the reason and the unmatched
// jev_* tools are still listed.
type checkResult struct {
	Flavor         string         `json:"flavor"`
	Matched        []string       `json:"matched,omitempty"`
	Unmatched      []string       `json:"unmatched,omitempty"`
	Ops            []opRowJSON    `json:"ops"`
	Probes         []probeRowJSON `json:"probes,omitempty"`
	Summary        *checkSummary  `json:"summary,omitempty"`
	Error          string         `json:"error,omitempty"`
	errAfterReport string         // returned as the command error after the report prints
}

// runJevOp runs one canonical op end to end inside an open session: detect
// the flavor, then delegate to runJevDetected. The REPL calls this per op
// against its one session; the one-shot op commands route through
// runJevTargeted instead. Callers own the connection and pass their output
// writers (the op* pattern).
func runJevOp(ctx context.Context, session *mcp.ClientSession, out, errOut io.Writer, op jev.OpKind, q jev.Question, setFlags map[string]bool) error {
	adapter, toolNames, err := detectJev(ctx, session)
	if err != nil {
		return err
	}
	if adapter == nil {
		// Server-supplied names: filter each before the Join so a hostile
		// tool name cannot carry escapes into the exit-1 error text.
		names := make([]string, 0, len(toolNames))
		for _, name := range toolNames {
			names = append(names, sanitizeNote(name))
		}
		return fmt.Errorf("no known Jev flavor detected (jev tools present: %s)", strings.Join(names, ", "))
	}
	return runJevDetected(ctx, adapter, toolNames, sessionInvoke(session), out, errOut, op, q, setFlags)
}

// invokeFunc is the seam between a jev op and its transport: an open MCP
// session's CallTool on the MCP path, the native typesafe client's
// SystemOne POST on the native path. Both hand back the tool result the
// adapter's Parse consumes, so the mapping and rendering chain runs
// unchanged over either wire.
type invokeFunc func(ctx context.Context, tool string, args map[string]any) (*mcp.CallToolResult, error)

// sessionInvoke adapts an open session to the invoker seam.
func sessionInvoke(session *mcp.ClientSession) invokeFunc {
	return func(ctx context.Context, tool string, args map[string]any) (*mcp.CallToolResult, error) {
		return session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	}
}

// runJevDetected is the post-detect body of runJevOp: map and build the
// call, warn about flags the mapping drops, execute through the invoker,
// and render. toolNames is the inventory the membership check runs against
// — the server's jev tool list on the MCP path, the native flavor's
// Vocabulary on the typesafe path (nil would fail every native op with the
// membership error before any wire call). An isError result still prints
// the document first, then fails with format.ErrToolError — the tools call
// semantics.
func runJevDetected(ctx context.Context, adapter jev.Adapter, toolNames []string, invoke invokeFunc, out, errOut io.Writer, op jev.OpKind, q jev.Question, setFlags map[string]bool) error {
	for _, warning := range droppedFlagWarnings(adapter.Name(), op, setFlags) {
		_, _ = fmt.Fprintln(errOut, warning)
	}
	sup := adapter.Supports(op)
	if !sup.Supported {
		return fmt.Errorf("unsupported op %q on the %s flavor: %s", op, adapter.Name(), sanitizeNote(sup.Note))
	}
	tool, args, err := adapter.Build(op, q)
	if err != nil {
		return err
	}
	if !slices.Contains(toolNames, tool) {
		return fmt.Errorf("tool %s is not exposed by this server", tool)
	}
	res, err := invoke(ctx, tool, args)
	if err != nil {
		return fmt.Errorf("call tool %s: %w", tool, err)
	}
	doc := jevResultJSON{Flavor: adapter.Name(), Tool: tool, Verdicts: []jev.Verdict{}}
	if res.IsError {
		doc.Error = resultErrorText(res)
		if ui.Current == ui.JSON {
			if err := format.EmitJSON(out, doc); err != nil {
				return err
			}
		} else {
			_, _ = fmt.Fprintln(errOut, doc.Error)
		}
		return format.ErrToolError
	}
	verdicts, err := adapter.Parse(op, res)
	if err != nil {
		return err
	}
	doc.Verdicts = verdicts
	for _, v := range verdicts {
		if v.Escalate {
			doc.Escalated = true
		}
	}
	if ui.Current == ui.JSON {
		return format.EmitJSON(out, doc)
	}
	return format.JevVerdicts(out, verdicts, ui.Current == ui.Plain)
}

// detectJev lists the server's tools and resolves the Jev adapter. It
// returns every jev_* tool name present (matched plus unmatched — the
// caller's no-flavor error names them so the user can see what the server
// does expose).
func detectJev(ctx context.Context, session *mcp.ClientSession) (jev.Adapter, []string, error) {
	res, err := session.ListTools(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("list tools: %w", err)
	}
	adapter, matched, unmatched := jev.AdapterFor(res.Tools)
	return adapter, slices.Concat(matched, unmatched), nil
}

// askSetFlags records which ask flags the user actually set, so the mapping
// can warn about the ones it drops — one stderr line per flag, in every
// output mode (the --client-secret precedent).
func askSetFlags(cmd *cobra.Command) map[string]bool {
	set := map[string]bool{}
	for _, name := range []string{"evidence", "priorities", "context", "threshold"} {
		if cmd.Flags().Changed(name) {
			set["--"+name] = true
		}
	}
	return set
}

// droppedByFlavorOp lists the ask flags each mapping cannot carry. The
// typesafe rows drop the same three flags everywhere: the API has no
// evidence, priorities or threshold slots, while --context IS the request
// state (carried) and --opt/--levels feed the criteria (carried).
var droppedByFlavorOp = map[string]map[jev.OpKind][]string{
	"jkudish": {
		jev.OpKindNoul:   {"--evidence", "--priorities"},
		jev.OpKindChoice: {"--context", "--threshold"},
	},
	"jev-use": {
		jev.OpKindNoul:   {"--evidence", "--priorities"},
		jev.OpKindChoice: {"--evidence", "--priorities"},
		jev.OpKindScore:  {"--evidence", "--priorities"},
	},
	"typesafe": {
		jev.OpKindNoul:   {"--evidence", "--priorities", "--threshold"},
		jev.OpKindChoice: {"--evidence", "--priorities", "--threshold"},
		jev.OpKindScore:  {"--evidence", "--priorities", "--threshold"},
	},
}

// droppedFlagWarnings names every user-set flag the mapping drops.
func droppedFlagWarnings(flavor string, op jev.OpKind, set map[string]bool) []string {
	var warnings []string
	for _, flag := range droppedByFlavorOp[flavor][op] {
		if set[flag] {
			warnings = append(warnings, fmt.Sprintf("warning: %s is not carried by the %s %s mapping; ignoring", flag, flavor, op))
		}
	}
	return warnings
}

// ---------------------------------------------------------------------------
// The native typesafe target: the op commands route here when the --url
// host is a typesafe one (the flavor is selected by URL, never by tool
// inventory — jev.Typesafe never joins the flavors slice).
// ---------------------------------------------------------------------------

// runJevTargeted routes one op command to its target: a typesafe-host --url
// goes to the native System One path, everything else rides
// runWithConnection byte-unchanged. The exactly-one-of rule still validates
// first — the native branch never opens a session, so without this check a
// --command next to a typesafe --url would be silently ignored. The
// predicate is the --url host only — a --command target is MCP by
// definition.
func runJevTargeted(ctx context.Context, f *GlobalFlags, out, errOut io.Writer, op jev.OpKind, q jev.Question, setFlags map[string]bool) error {
	if f != nil {
		if err := (&connection.Options{Command: f.Command, URL: f.URL}).Validate(); err != nil {
			return err
		}
	}
	if f != nil && f.URL != "" && jev.IsTypesafeTarget(f.URL) {
		return runJevTypesafe(ctx, f, out, errOut, op, q, setFlags)
	}
	return runWithConnection(ctx, f, errOut, func(ctx context.Context, session *mcp.ClientSession) error {
		return runJevOp(ctx, session, out, errOut, op, q, setFlags)
	})
}

// runJevTypesafe runs one op against the native System One API: the shared
// prologue, then the same detect-free op body through the client invoker —
// toolNames is the adapter's Vocabulary so the membership check keeps its
// meaning. The per-RunE --timeout window (the tus verb pattern) bounds
// secret resolution and the POST: an http.Client has no default timeout, so
// a hung API must fail at --timeout, never hang. The spinner decorates the
// wire op the way runWithConnection decorates the connect (stderr only,
// silent in --json); the label joins the check command's "… Jev on
// <target>" family.
func runJevTypesafe(ctx context.Context, f *GlobalFlags, out, errOut io.Writer, op jev.OpKind, q jev.Question, setFlags map[string]bool) error {
	ctx, cancel := context.WithTimeout(ctx, f.Timeout)
	defer cancel()
	invoke, err := typesafePrologue(ctx, f, errOut)
	if err != nil {
		return err
	}
	return ui.RunWithSpinner(ctx, "asking Jev on "+f.URL, func(ctx context.Context) error {
		return runJevDetected(ctx, jev.Typesafe, jev.Typesafe.Vocabulary(), invoke, out, errOut, op, q, setFlags)
	})
}

// jevAuthGate validates --auth for the native typesafe path — shared by the
// op path and check's native branch. The header rides the resolved secret,
// not the --auth mode, so none and bearer are the only meaningful modes;
// anything else is refused before any network I/O (an --auth oauth run
// against a typesafe target must never fire discovery at the judgment API).
func jevAuthGate(f *GlobalFlags) error {
	if f.Auth != "none" && f.Auth != "bearer" {
		return fmt.Errorf("the typesafe API target takes a static bearer key (--client-secret); --auth %s is not supported here", f.Auth)
	}
	return nil
}

// typesafePrologue is the native prologue both entry points share (the op
// path and check's native branch): the --auth gate, secret resolution
// (bws:// --client-secret and MCPCLI_CLIENT_SECRET), the bearer contract
// restated verbatim where bearer.Build no longer runs, endpoint resolution
// (TYPESAFE_BASE_URL wins, SDK parity; else the --url), and the client
// build. The caller owns the --timeout window: runJevTypesafe carves one
// around prologue + POST, check's native branch a prologue-only window —
// expandSecretRefs does live network I/O, so neither may run unbounded.
func typesafePrologue(ctx context.Context, f *GlobalFlags, errOut io.Writer) (invokeFunc, error) {
	if err := jevAuthGate(f); err != nil {
		return nil, err
	}
	if _, err := expandSecretRefs(ctx, f, errOut); err != nil {
		return nil, err
	}
	if f.Auth == "bearer" && auth.ResolveCredentials(f.ClientID, f.ClientSecret).ClientSecret == "" {
		return nil, errors.New("bearer auth requires a token: pass --client-secret or set MCPCLI_CLIENT_SECRET")
	}
	endpoint := jev.TypesafeEndpoint(f.URL)
	if base := os.Getenv("TYPESAFE_BASE_URL"); base != "" {
		endpoint = strings.TrimRight(base, "/") + "/v1/systemone"
	}
	client := jev.NewTypesafeClient(endpoint, f.ClientSecret, f.Insecure)
	// The native API has one fixed endpoint, not named tools: the tool
	// parameter is dropped here so the seam stays uniform across wires.
	return func(ctx context.Context, _ string, args map[string]any) (*mcp.CallToolResult, error) {
		return client.SystemOne(ctx, args)
	}, nil
}

// parseGateInput decodes gate --input: inline JSON, or stdin via "-".
// encoding/json accepts null into a map without error, so the nil check is
// load-bearing — a null input is a usage error, not an empty argument set.
// The bytes must be valid UTF-8 on both paths (readArgsInput does not
// validate, and the inline path takes raw argv) with the first invalid
// offset named: no silent U+FFFD replacement into the gate's tool-call
// input.
func parseGateInput(input string) (map[string]any, error) {
	data := []byte(input)
	if input == "-" {
		d, err := readArgsInput(input)
		if err != nil {
			return nil, err
		}
		data = d
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("gate --input: not valid UTF-8 (first invalid byte at offset %d)", utf8InvalidOffset(data))
	}
	var args map[string]any
	if err := json.Unmarshal(data, &args); err != nil {
		return nil, fmt.Errorf("gate --input: expected a JSON object: %w", err)
	}
	if args == nil {
		return nil, errors.New("gate --input: expected a JSON object")
	}
	return args, nil
}

// cleanLabels validates --opt entries: trimmed, non-empty, no duplicates.
func cleanLabels(opts []string) ([]string, error) {
	seen := make(map[string]bool, len(opts))
	out := make([]string, 0, len(opts))
	for _, raw := range opts {
		label := strings.TrimSpace(raw)
		if label == "" {
			return nil, fmt.Errorf("invalid --opt %q: expected a non-empty label", raw)
		}
		if seen[label] {
			return nil, fmt.Errorf("invalid --opt %q: duplicate label", raw)
		}
		seen[label] = true
		out = append(out, label)
	}
	return out, nil
}

// splitLevels splits --levels on commas, trimming each segment; any empty
// segment (including a trailing comma) is an error.
func splitLevels(raw string) ([]string, error) {
	parts := strings.Split(raw, ",")
	for _, p := range parts {
		if strings.TrimSpace(p) == "" {
			return nil, fmt.Errorf("invalid --levels %q: segments must be non-empty", raw)
		}
	}
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts, nil
}

// resultErrorText extracts an isError result's text (its first text block),
// bounded to one line.
func resultErrorText(res *mcp.CallToolResult) string {
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			return shortError(errors.New(tc.Text))
		}
	}
	return "tool returned an error"
}

// sanitizeNote renders untrusted text for an error message or table cell:
// printable Unicode per unicode.IsPrint, control/bidi/zero-width runes
// collapsed to a single space, capped at 160 runes — so nothing exotic can
// reach the output while the operator's own non-ASCII text survives. Only a
// trailing collapsed space is trimmed: a leading one cannot occur, so
// legitimate edge whitespace in the operator's own text renders intact. The
// format package's safePrint is the twin of this helper (format must not
// import internal/cli).
func sanitizeNote(note string) string {
	var b strings.Builder
	space := false
	written := 0
	for _, r := range note {
		switch {
		case unicode.IsPrint(r):
			b.WriteRune(r)
			space = false
			written++
		case !space && written > 0:
			b.WriteByte(' ')
			space = true
			written++
		}
		if written >= 160 {
			return strings.TrimRight(b.String(), " ") + "..."
		}
	}
	return strings.TrimRight(b.String(), " ")
}

// runJevCheck performs the whole check: route a typesafe-host --url to the
// native branch before any MCP work, else open one session (honoring --auth,
// as compat's probes do), detect the flavor, build the report, and with
// probe run the battery. Each probe owns its own --timeout window carved
// from ctx; the connect/list phase shares one window.
func runJevCheck(ctx context.Context, f *GlobalFlags, probe, skipOnAuth bool, cmd *cobra.Command) (checkResult, error) {
	if f.URL != "" && jev.IsTypesafeTarget(f.URL) {
		return runJevCheckTypesafe(ctx, f, probe, skipOnAuth, cmd)
	}
	res := checkResult{Ops: []opRowJSON{}}

	// The connect phase gets one --timeout window, like runWithConnection.
	cctx, cancel := context.WithTimeout(ctx, f.Timeout)
	defer cancel()
	// Secret references resolve before the session opens, on this same
	// window: the expanded client secret feeds auth.Params below and the
	// env map (stdio runs only) rides THIS Options construction.
	env, err := expandSecretRefs(cctx, f, cmd.ErrOrStderr())
	if err != nil {
		return res, err
	}
	provider, err := auth.ProviderFor(f.Auth)
	if err != nil {
		return res, err
	}
	target := f.URL
	if target == "" {
		target = f.Command
	}
	handler, cleanup, err := provider.Build(cctx, auth.Params{
		Target:   target,
		Creds:    auth.ResolveCredentials(f.ClientID, f.ClientSecret),
		Stderr:   os.Stderr,
		Stdin:    os.Stdin,
		Flow:     f.AuthFlow,
		Resource: f.Resource,
	})
	if err != nil {
		return res, err
	}
	if cleanup != nil {
		defer cleanup()
	}
	var tracer *trace.Tracer
	if f.Trace || f.Verbose {
		tracer = trace.New(f.Verbose)
	}
	session, err := connection.Open(cctx, &connection.Options{
		Command:         f.Command,
		URL:             f.URL,
		Auth:            f.Auth,
		ProtocolVersion: f.Protocol,
		AuthHandler:     handler,
		Env:             env,
		Insecure:        f.Insecure,
		Tracer:          tracer,
		Label:           "jev check",
	})
	if err != nil {
		return res, err
	}
	defer func() { _ = session.Close() }()

	tools, err := session.ListTools(cctx, nil)
	if err != nil {
		return res, fmt.Errorf("list tools: %w", err)
	}
	adapter, matched, unmatched := jev.AdapterFor(tools.Tools)
	res.Matched, res.Unmatched = matched, unmatched
	if adapter == nil {
		res.Error = "no known Jev flavor detected"
		res.errAfterReport = res.Error
		return res, errors.New(res.Error)
	}
	res.Flavor = adapter.Name()

	for _, op := range []jev.OpKind{jev.OpKindNoul, jev.OpKindChoice, jev.OpKindScore, jev.OpKindVerify, jev.OpKindScreen, jev.OpKindGate} {
		row := opRowJSON{Op: op.String()}
		sup := adapter.Supports(op)
		if sup.Supported {
			row.OK = true
			row.Via = sup.Via
			if note := schemaDriftNote(tools.Tools, adapter, op); note != "" {
				row.Note = note
			}
		} else {
			row.Note = sanitizeNote(sup.Note)
		}
		res.Ops = append(res.Ops, row)
	}

	if !probe {
		return res, nil
	}

	// The battery: the flavor's fixtures plus one skip row per unmatched
	// jev_* tool (unknown to the adapter — reachable via tools call). A
	// probe whose tool the server does not list is a skip row too (the op
	// path's membership check): a partial inventory is availability data,
	// not a failed battery.
	probes := adapter.Probes()
	toolNames := slices.Concat(matched, unmatched)
	for _, name := range unmatched {
		probes = append(probes, jev.Probe{Tool: name, SkipReason: "not a canonical Jev tool; call it directly via tools call"})
	}
	rows := make([]probeRowJSON, 0, len(probes))
	summary := checkSummary{}
	aborted, abortDetail := false, ""
	for _, p := range probes {
		switch {
		case aborted:
			rows = append(rows, probeRowJSON{Tool: p.Tool, Status: probeSkipped, Detail: "not run: battery aborted on " + abortDetail})
			summary.Skipped++
		case p.SkipReason != "":
			rows = append(rows, probeRowJSON{Tool: p.Tool, Status: probeSkipped, Detail: p.SkipReason})
			summary.Skipped++
		case !slices.Contains(toolNames, p.Tool):
			rows = append(rows, probeRowJSON{Tool: p.Tool, Status: probeSkipped, Detail: "not listed by this server"})
			summary.Skipped++
		default:
			row, abort, authAbort := runJevProbe(ctx, sessionInvoke(session), f, adapter, p, skipOnAuth)
			rows = append(rows, row)
			countRow(&summary, row)
			if abort {
				aborted = true
				if authAbort {
					abortDetail = "auth-class error"
					if skipOnAuth {
						_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "warning: provider key rejected (auth/billing) — probes skipped")
					}
				} else {
					abortDetail = "error"
				}
			}
		}
	}
	res.Probes = rows
	res.Summary = &summary
	if tracer != nil {
		if ui.Current == ui.JSON {
			_ = tracer.EmitJSON(cmd.ErrOrStderr())
		} else {
			_ = tracer.Render(cmd.ErrOrStderr(), ui.Current == ui.Plain, f.Verbose)
		}
	}
	if summary.Errors > 0 {
		res.errAfterReport = fmt.Sprintf("jev check: %d of %d probes failed; see the report", summary.Errors, len(rows))
	}
	return res, nil
}

// runJevCheckTypesafe is jev check's native branch, routed before the MCP
// prologue: no session is opened (provider.Build and connection.Open are
// skipped together — an --auth oauth run against a typesafe URL must never
// fire discovery/OAuth at the judgment API), so the report comes from the
// adapter's Supports matrix with the schema-drift notes skipped (there is
// no inventory to compare) and the battery runs the flavor's probes without
// the inventory arms (no unmatched-tool rows, no membership skips — the
// Vocabulary pin already carries the one probe). The prologue-only
// --timeout window is the cctx twin of the MCP branch's connect window;
// each probe still carves its own window from the command ctx, never from
// this one. No tracer on this branch (the tus family posture: no MCP round
// trips to time). A prologue failure returns before Flavor is set, so the
// caller treats it like a connect failure — error only, no document.
func runJevCheckTypesafe(ctx context.Context, f *GlobalFlags, probe, skipOnAuth bool, cmd *cobra.Command) (checkResult, error) {
	res := checkResult{Ops: []opRowJSON{}}

	cctx, cancel := context.WithTimeout(ctx, f.Timeout)
	defer cancel()
	invoke, err := typesafePrologue(cctx, f, cmd.ErrOrStderr())
	if err != nil {
		return res, err
	}

	adapter := jev.Typesafe
	res.Flavor = adapter.Name()
	for _, op := range []jev.OpKind{jev.OpKindNoul, jev.OpKindChoice, jev.OpKindScore, jev.OpKindVerify, jev.OpKindScreen, jev.OpKindGate} {
		row := opRowJSON{Op: op.String()}
		sup := adapter.Supports(op)
		if sup.Supported {
			row.OK = true
			row.Via = sup.Via
		} else {
			row.Note = sanitizeNote(sup.Note)
		}
		res.Ops = append(res.Ops, row)
	}

	if !probe {
		return res, nil
	}

	rows := make([]probeRowJSON, 0, len(adapter.Probes()))
	summary := checkSummary{}
	aborted, abortDetail := false, ""
	for _, p := range adapter.Probes() {
		switch {
		case aborted:
			rows = append(rows, probeRowJSON{Tool: p.Tool, Status: probeSkipped, Detail: "not run: battery aborted on " + abortDetail})
			summary.Skipped++
		case p.SkipReason != "":
			rows = append(rows, probeRowJSON{Tool: p.Tool, Status: probeSkipped, Detail: p.SkipReason})
			summary.Skipped++
		default:
			row, abort, authAbort := runJevProbe(ctx, invoke, f, adapter, p, skipOnAuth)
			rows = append(rows, row)
			countRow(&summary, row)
			if abort {
				aborted = true
				if authAbort {
					abortDetail = "auth-class error"
					if skipOnAuth {
						_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "warning: provider key rejected (auth/billing) — probes skipped")
					}
				} else {
					abortDetail = "error"
				}
			}
		}
	}
	res.Probes = rows
	res.Summary = &summary
	if summary.Errors > 0 {
		res.errAfterReport = fmt.Sprintf("jev check: %d of %d probes failed; see the report", summary.Errors, len(rows))
	}
	return res, nil
}

// countRow folds one row into the summary. The five counts must always sum
// to the number of rows — the invariant tests and the CI lane's jq assert.
func countRow(s *checkSummary, row probeRowJSON) {
	switch row.Status {
	case probeOK:
		s.OK++
	case probeEscalate:
		s.Escalate++
	case probeSkipped:
		s.Skipped++
	case probeAuthSkip:
		s.AuthSkipped++
	default:
		s.Errors++
	}
}

// runJevProbe executes one battery probe under its own --timeout window and
// returns its row plus whether the battery aborts. The probe rides the
// invoker seam — an MCP CallTool or the native client's POST — with the
// window carved from the command ctx either way. An auth-class error is
// auth_skipped in skip mode (data, exit 0 downstream) and a plain error in
// fail mode; every other error aborts with exit 1 either way.
func runJevProbe(ctx context.Context, invoke invokeFunc, f *GlobalFlags, adapter jev.Adapter, p jev.Probe, skipOnAuth bool) (row probeRowJSON, abort, authAbort bool) {
	row = probeRowJSON{Tool: p.Tool}
	pctx, cancel := context.WithTimeout(ctx, f.Timeout)
	defer cancel()
	res, err := invoke(pctx, p.Tool, p.Args)
	authStatus := func(detail string) (probeRowJSON, bool, bool) {
		if skipOnAuth {
			return probeRowJSON{Tool: p.Tool, Status: probeAuthSkip, Detail: "auth-class (heuristic): " + detail}, true, true
		}
		return probeRowJSON{Tool: p.Tool, Status: probeError, Detail: detail}, true, true
	}
	switch {
	case err != nil && errors.Is(err, context.DeadlineExceeded):
		row.Status = probeError
		row.Detail = "probe timed out after " + f.Timeout.String()
		return row, true, false
	case err != nil:
		if jev.IsAuthError(err) {
			return authStatus(shortError(err))
		}
		row.Status = probeError
		row.Detail = shortError(err)
		return row, true, false
	case res.IsError:
		text := resultErrorText(res)
		if jev.IsAuthError(errors.New(text)) {
			return authStatus(text)
		}
		row.Status = probeError
		row.Detail = text
		return row, true, false
	}
	row.Status = probeOK
	// Escalation is data: surface it when the probe maps to a canonical op
	// whose verdicts escalated. Parse failures do not fail the probe — the
	// tool answered; the diagnostics in the ops matrix cover shape drift.
	if op := probeOp(adapter, p.Tool); op != jev.OpKindUnknown {
		if verdicts, err := adapter.Parse(op, res); err == nil {
			for _, v := range verdicts {
				if v.Escalate {
					row.Status = probeEscalate
				}
			}
		}
	}
	return row, false, false
}

// probeOp finds the canonical op a probed tool maps onto, so the battery can
// surface escalation from tools with canonical shapes.
func probeOp(adapter jev.Adapter, tool string) jev.OpKind {
	for _, op := range []jev.OpKind{jev.OpKindNoul, jev.OpKindChoice, jev.OpKindScore, jev.OpKindVerify, jev.OpKindScreen, jev.OpKindGate} {
		if s := adapter.Supports(op); s.Supported && s.Via == tool {
			return op
		}
	}
	return jev.OpKindUnknown
}

// schemaDriftNote compares a sample built call's argument keys against the
// tool's declared input schema, as a data note on the support matrix — never
// a failure (schemas drift without the wire breaking).
func schemaDriftNote(tools []*mcp.Tool, adapter jev.Adapter, op jev.OpKind) string {
	sup := adapter.Supports(op)
	sample, args, err := adapter.Build(op, jev.Question{
		Text:     "schema sample",
		Claims:   []string{"schema sample"},
		Evidence: []string{"schema sample"},
		Options:  []string{"a", "b"},
		Levels:   []string{"a", "b"},
		Tool:     "schema sample",
		Input:    map[string]any{"k": "v"},
	})
	if err != nil || sample != sup.Via {
		return ""
	}
	for _, t := range tools {
		if t == nil || t.Name != sample {
			continue
		}
		schema, ok := t.InputSchema.(map[string]any)
		if !ok {
			return ""
		}
		props, ok := schema["properties"].(map[string]any)
		if !ok {
			return ""
		}
		var missing []string
		for key := range args {
			if _, declared := props[key]; !declared {
				missing = append(missing, key)
			}
		}
		if len(missing) == 0 {
			return ""
		}
		slices.Sort(missing)
		return "schema drift: " + sample + " does not declare " + strings.Join(missing, ", ")
	}
	return ""
}

// writeJevCheckReport renders the support matrix, the battery table (when
// probed), and the summary line. Rich uses the Unicode border; Plain the
// ASCII border.
func writeJevCheckReport(w io.Writer, res checkResult) error {
	border := lipgloss.NormalBorder()
	if ui.Current == ui.Plain {
		border = lipgloss.ASCIIBorder()
	}
	t := table.New().Border(border).Headers("OP", "SUPPORTED", "VIA / NOTE")
	for _, row := range res.Ops {
		supported := ui.IconFail + " no"
		via := row.Note
		if row.OK {
			supported = ui.IconSuccess + " yes"
			via = row.Via
			if row.Note != "" {
				via += " (" + row.Note + ")"
			}
		}
		if ui.Current == ui.Plain {
			supported = map[bool]string{true: "OK: yes", false: "ERROR: no"}[row.OK]
		}
		t.Row(row.Op, supported, via)
	}
	if err := format.WriteTable(w, t); err != nil {
		return err
	}
	if res.Summary == nil {
		return nil
	}
	bt := table.New().Border(border).Headers("TOOL", "STATUS", "DETAIL")
	for _, row := range res.Probes {
		// The tool name is server-supplied: filter at the render call so
		// every arm (skip rows and battery-aborted rows alike) is covered,
		// while the --json probes[].tool fields keep the raw names.
		bt.Row(sanitizeNote(row.Tool), probeStatusCell(row.Status), row.Detail)
	}
	if err := format.WriteTable(w, bt); err != nil {
		return err
	}
	s := res.Summary
	_, err := fmt.Fprintf(w, "probes: %d ok, %d escalated, %d skipped, %d auth_skipped, %d errors\n",
		s.OK, s.Escalate, s.Skipped, s.AuthSkipped, s.Errors)
	return err
}

// probeStatusCell renders a battery status for the table: icons in Rich,
// ASCII labels in Plain.
func probeStatusCell(status string) string {
	if ui.Current == ui.Plain {
		switch status {
		case probeOK:
			return "OK"
		case probeEscalate:
			return "WARN: escalate"
		case probeSkipped:
			return "SKIP"
		case probeAuthSkip:
			return "SKIP: auth"
		default:
			return "ERROR"
		}
	}
	switch status {
	case probeOK:
		return ui.IconSuccess + " ok"
	case probeEscalate:
		return ui.IconWarn + " escalate"
	case probeSkipped:
		return "skip"
	case probeAuthSkip:
		return ui.IconWarn + " auth_skipped"
	default:
		return ui.IconFail + " error"
	}
}
