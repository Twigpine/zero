package tui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/credstore"
	"github.com/Twigpine/zero/internal/doctor"
	"github.com/Twigpine/zero/internal/modelregistry"
	"github.com/Twigpine/zero/internal/oauth"
	"github.com/Twigpine/zero/internal/providercatalog"
	"github.com/Twigpine/zero/internal/providermodelcatalog"
	"github.com/Twigpine/zero/internal/providers"
	"github.com/Twigpine/zero/internal/redaction"
	zsearch "github.com/Twigpine/zero/internal/search"
)

const doctorStatusRowID = "doctor/status"

// searchCommandSeq numbers the searches of the process, not of one model: a BTW
// conversation and its parent both start searches, and their rows must differ.
var searchCommandSeq atomic.Uint64

func (m model) startDoctorCommand(args string) (model, tea.Cmd) {
	connectivity, fix, help, err := parseDoctorCommandArgs(args)
	if err != nil {
		m.transcript = reduceTranscript(m.transcript, transcriptAction{kind: actionAppendSystem, text: doctorUsageText(commandStatusBlocked, err.Error())})
		return m, nil
	}
	if help {
		m.transcript = reduceTranscript(m.transcript, transcriptAction{kind: actionAppendSystem, text: doctorUsageText(commandStatusInfo, "Show local diagnostics for provider, model, sandbox, LSP, and backend setup.")})
		return m, nil
	}
	if fix {
		return m.startDoctorFixCommand()
	}
	if !connectivity {
		m = m.setDoctorStatusRow(m.doctorText(false))
		return m, nil
	}

	m.doctorCommandSeq++
	id := m.doctorCommandSeq
	snapshot := m
	m.doctorInFlight = true
	m.doctorFrame = 0
	m = m.setDoctorStatusRow(m.doctorConnectivityRunningText())
	return m, tea.Batch(func() tea.Msg {
		return doctorCommandResultMsg{id: id, text: snapshot.doctorText(true)}
	}, m.spinner.Tick)
}

func (m model) startDoctorFixCommand() (model, tea.Cmd) {
	report := doctor.Run(m.doctorOptions(false))
	if doctorReportNeedsProviderSetup(report) {
		if m.pending {
			m.transcript = reduceTranscript(m.transcript, transcriptAction{kind: actionAppendSystem, text: doctorFixBusyText()})
			return m, nil
		}
		m.providerWizard = m.newProviderWizard()
		m.clearSuggestions()
		m.transcript = reduceTranscript(m.transcript, transcriptAction{kind: actionAppendSystem, text: doctorFixProviderSetupText()})
		return m, nil
	}
	if doctorReportCanProbeConnectivity(report) {
		return m.startDoctorCommand("--connectivity")
	}
	m.transcript = reduceTranscript(m.transcript, transcriptAction{kind: actionAppendSystem, text: doctorFixPlanText(report)})
	return m, nil
}

func (m model) doctorText(connectivity bool) string {
	report := doctor.Run(m.doctorOptions(connectivity))
	return renderCommandOutput(doctorCommandOutput(report, nil))
}

func parseDoctorCommandArgs(args string) (connectivity bool, fix bool, help bool, err error) {
	for _, field := range strings.Fields(args) {
		switch strings.ToLower(field) {
		case "--connectivity", "connectivity":
			connectivity = true
		case "--fix", "fix":
			fix = true
		case "-h", "--help", "help":
			help = true
		default:
			return false, false, false, fmt.Errorf("unknown doctor flag %q", field)
		}
	}
	if connectivity && fix {
		return false, false, false, fmt.Errorf("choose either %q or %q, not both", "fix", "--connectivity")
	}
	return connectivity, fix, help, nil
}

func doctorReportNeedsProviderSetup(report doctor.Report) bool {
	for _, id := range []string{"provider.config", "provider.model"} {
		if check := report.Check(id); check != nil && check.Status == doctor.StatusFail {
			return true
		}
	}
	return false
}

func doctorReportCanProbeConnectivity(report doctor.Report) bool {
	check := report.Check("provider.connectivity")
	return check != nil && check.Status != doctor.StatusPass
}

func doctorUsageText(status commandStatus, message string) string {
	return renderCommandOutput(commandOutput{
		Title:  "Diagnostics",
		Status: status,
		Sections: []commandSection{{
			Title: "Usage",
			Lines: []string{
				message,
				"/doctor",
				"/doctor fix",
				"/doctor --connectivity",
				"/health",
			},
		}},
	})
}

func doctorFixProviderSetupText() string {
	return renderCommandOutput(commandOutput{
		Title:  "Diagnostics fix",
		Status: commandStatusInfo,
		Sections: []commandSection{{
			Title: "Provider",
			Lines: []string{"Opening provider setup. Choose a provider, add credentials, then select a model."},
		}},
		Hints: []string{"Esc closes setup"},
	})
}

func doctorFixBusyText() string {
	return renderCommandOutput(commandOutput{
		Title:  "Diagnostics fix",
		Status: commandStatusWarning,
		Sections: []commandSection{{
			Title: "Provider",
			Lines: []string{"Cannot open provider setup while a run is active."},
		}},
		Hints: []string{"stop the current run, then retry /doctor fix"},
	})
}

func doctorFixPlanText(report doctor.Report) string {
	return renderCommandOutput(commandOutput{
		Title:  "Diagnostics fix",
		Status: doctorCommandStatus(report),
		Sections: []commandSection{{
			Title: "Next actions",
			Lines: doctorFixLines(report),
		}},
		Hints: []string{"run /doctor --connectivity to recheck provider health"},
	})
}

func doctorFixLines(report doctor.Report) []string {
	lines := []string{}
	hasIssue := false
	for _, check := range report.Checks {
		if check.Status == doctor.StatusPass {
			continue
		}
		hasIssue = true
		switch check.ID {
		case "sandbox.backend":
			if remedy := doctorCheckDetailString(check, "remedy"); remedy != "" {
				lines = append(lines, "native sandbox: "+remedy)
			} else {
				lines = append(lines, "native sandbox: run zero sandbox policy --effective to inspect backend status")
			}
		case "lsp.servers":
			lines = append(lines, "language servers: install missing LSP binaries on PATH")
		case "provider.connectivity":
			lines = append(lines, "provider connectivity: run /doctor --connectivity")
		case "config.files", "config.validation":
			lines = append(lines, "config: run /provider to create or repair provider config")
		}
	}
	if len(lines) == 0 {
		if hasIssue {
			return []string{"No automatic fixes are available for the detected diagnostics."}
		}
		return []string{"No automatic fixes are available because diagnostics are already clean."}
	}
	return lines
}

func (m model) doctorConnectivityRunningText() string {
	return strings.Join([]string{
		"Checking provider",
		"Zero is probing the active endpoint. Keep typing; messages will queue until the check finishes.",
		m.doctorAnimationLine(),
		"provider: " + displayValue(m.providerName, displayValue(m.providerProfile.Name, "unknown")),
		"model: " + displayValue(m.modelName, displayValue(m.providerProfile.Model, "unknown")),
	}, "\n")
}

func (m model) doctorAnimationLine() string {
	frame := compactFrames[m.doctorFrame%len(compactFrames)]
	return frame + " checking provider connectivity..."
}

func (m model) setDoctorStatusRow(text string) model {
	row := transcriptRow{kind: rowSystem, id: doctorStatusRowID, tool: "doctor", text: text}
	for i := len(m.transcript) - 1; i >= 0; i-- {
		if m.transcript[i].id == doctorStatusRowID {
			m.transcript[i] = row
			// Settled alt-screen rows are cached across frames; force a rebuild
			// so an in-place update (e.g. the spinner tick) is reflected
			// immediately instead of serving the stale cached snapshot.
			if i < m.flushed {
				m.altScreenSettledWidth = 0
			}
			return m
		}
	}
	m.transcript = appendTranscriptRow(m.transcript, row)
	return m
}

// startSearchCommand runs the search outside Update, because it can take seconds
// with many stored sessions. Each search has its own row, so several can run.
func (m model) startSearchCommand(query string) (model, tea.Cmd) {
	query = strings.TrimSpace(query)
	if query == "" {
		m.transcript = reduceTranscript(m.transcript, transcriptAction{kind: actionAppendSystem, text: "Search\nusage: /search <query>"})
		return m, nil
	}
	rowID := fmt.Sprintf("search/%d", searchCommandSeq.Add(1))
	m.transcript = appendTranscriptRow(m.transcript, transcriptRow{
		kind: rowSystem,
		id:   rowID,
		// A row that is printed above the live view cannot be replaced any more.
		waiting: true,
		text:    fmt.Sprintf("Searching local sessions for %q...", redaction.RedactString(query, redaction.Options{})),
	})
	options := zsearch.Options{
		Store:        m.sessionStore,
		Limit:        5,
		ContextChars: 120,
		Now:          m.now,
	}
	return m, func() tea.Msg {
		return searchCommandResultMsg{rowID: rowID, text: searchText(query, options)}
	}
}

// searchRowIndex returns -1 when /clear or a session change removed the row.
func (m model) searchRowIndex(rowID string) int {
	return slices.IndexFunc(m.transcript, func(row transcriptRow) bool { return row.id == rowID })
}

// showSearchResult drops the result of a search whose row is gone, so that it
// does not turn up in a cleared transcript or in another session.
func (m model) showSearchResult(msg searchCommandResultMsg) model {
	index := m.searchRowIndex(msg.rowID)
	if index < 0 {
		return m
	}
	_, window, before := m.transcriptHitTestLayout()
	// A compaction may be reading the old rows in the background.
	m.transcript = slices.Clone(m.transcript)
	m.transcript[index].text = msg.text
	m.transcript[index].waiting = false
	_, _, after := m.transcriptHitTestLayout()
	return m.followRowHeight(index, window.start, before, after)
}

// followRowHeight keeps the read position and the selection on their text after
// a row got another height. All lines below the row moved by the difference.
func (m model) followRowHeight(rowIndex int, viewportTop int, before transcriptBodyLayout, after transcriptBodyLayout) model {
	oldRow, hadRow := before.rowSpan(rowIndex)
	newRow, hasRow := after.rowSpan(rowIndex)
	if !hadRow || !hasRow {
		return m
	}
	gained := newRow.height - oldRow.height
	// syncChatScroll adds all new lines to the scroll offset, which counts the
	// lines below the viewport. New lines above the viewport must not be added.
	if m.chatBodyLines > 0 && oldRow.startY < viewportTop {
		m.chatBodyLines += gained
	}
	for _, point := range []*transcriptSelectionPoint{&m.transcriptSelection.anchor, &m.transcriptSelection.cursor} {
		if point.bodyY >= oldRow.startY+oldRow.height {
			point.bodyY += gained
		}
	}
	return m.clearHover()
}

func searchText(query string, options zsearch.Options) string {
	result, err := zsearch.Sessions(query, options)
	if err != nil {
		return "Search\nerror: " + err.Error()
	}
	return zsearch.FormatResult(zsearch.RedactResult(result))
}

// resumeText is the text fallback for /resume — the no-session "none" message and
// the store-error message (the interactive picker handles the populated case). It
// also still backs the stacked-card list rendering as a defensive fallback.
func (m model) resumeText() string {
	// Defensive: a model without a session store (some fallback/test paths) must
	// render a safe message rather than panic on the nil dereference below.
	if m.sessionStore == nil {
		return renderCommandOutput(commandOutput{
			Title:  "Sessions",
			Status: commandStatusBlocked,
			Sections: []commandSection{{
				Title: "Store",
				Lines: []string{"session store unavailable"},
			}},
		})
	}
	// Only standalone conversations — not child/spec sub-runs, which an agent
	// spawns by the dozen and would otherwise flood the picker (the "… N more").
	sessions, err := m.sessionStore.ListResumable()
	if err != nil {
		return renderCommandOutput(commandOutput{
			Title:  "Sessions",
			Status: commandStatusBlocked,
			Sections: []commandSection{{
				Title: "Store",
				Lines: []string{"error: " + err.Error()},
			}},
		})
	}
	if len(sessions) == 0 {
		return renderCommandOutput(commandOutput{
			Title:  "Sessions",
			Status: commandStatusInfo,
			Sections: []commandSection{{
				Title: "Recent",
				Lines: []string{"none"},
			}},
		})
	}
	limit := len(sessions)
	if limit > 8 {
		limit = 8
	}
	// The list renders as stacked cards (renderSessionsCards); each record is
	// one session's fields joined by the unit separator so the renderer can
	// restyle them at the current width. Flow and data are unchanged.
	records := make([]string, 0, limit+1)
	for index := 0; index < limit; index++ {
		session := sessions[index]
		meta := strings.Join([]string{
			sanitizeCardField(displayValue(session.ModelID, "no model")),
			sanitizeCardField(displayValue(session.Provider, "no provider")),
			fmt.Sprintf("%d events", session.EventCount),
		}, " · ")
		records = append(records, strings.Join([]string{
			sanitizeCardField(session.SessionID),
			relativeAge(session.UpdatedAt, m.now()),
			sanitizeCardField(displayValue(session.Title, "untitled")),
			meta,
		}, sessionsCardFieldSep))
	}
	if len(sessions) > limit {
		records = append(records, fmt.Sprintf("… %d more · /resume <id>", len(sessions)-limit))
	} else {
		records = append(records, "use /resume latest or /resume <id> to load a session")
	}
	return sessionsCardsPrefix + strings.Join(records, "\n")
}

const (
	// sessionsCardsPrefix marks a resumeText payload that renders as stacked
	// session cards instead of a plain system note.
	sessionsCardsPrefix = "\x00sessions\x00"
	// sessionsCardFieldSep separates the id/age/title/meta fields of one card.
	sessionsCardFieldSep = "\x1f"
)

type modelSwitchCompactionRequest struct {
	CurrentModel         string
	TargetModel          string
	CurrentProvider      string
	TargetProvider       string
	CurrentContextWindow int
	TargetContextWindow  int
	EstimatedTokens      int
	SessionEventCount    int
	CompactRequests      int
}

type modelSwitchCompactionDecision struct {
	RequestCompaction bool
	Reason            string
}

type modelSwitchCompactionPolicy interface {
	BeforeModelSwitch(modelSwitchCompactionRequest) modelSwitchCompactionDecision
}

type defaultModelSwitchCompactionPolicy struct{}

func (defaultModelSwitchCompactionPolicy) BeforeModelSwitch(request modelSwitchCompactionRequest) modelSwitchCompactionDecision {
	if request.CompactRequests > 0 || request.SessionEventCount <= tuiCompactionPreserveLast {
		return modelSwitchCompactionDecision{}
	}
	if request.TargetContextWindow <= 0 || request.EstimatedTokens <= 0 {
		return modelSwitchCompactionDecision{}
	}
	threshold := int(float64(request.TargetContextWindow) * 0.8)
	if request.EstimatedTokens < threshold {
		return modelSwitchCompactionDecision{}
	}
	return modelSwitchCompactionDecision{
		RequestCompaction: true,
		Reason:            fmt.Sprintf("estimated context %s tokens is near target context %s tokens", formatContextWindow(request.EstimatedTokens), formatContextWindow(request.TargetContextWindow)),
	}
}

var modelSwitchCompactionGuard modelSwitchCompactionPolicy = defaultModelSwitchCompactionPolicy{}

// sanitizeCardField strips the card protocol's separator byte and every
// control rune from user-controlled values (titles can legally contain
// anything --session-title was given, and a directory name can legally
// contain an ESC byte on Unix). Line separators and tabs become spaces so
// words stay apart; the remaining controls — ESC/CSI/OSC initiators, BEL, BS,
// VT, NEL, NUL — are dropped outright, since any of them can repaint the
// terminal or shift cells when the value lands in a rendered row.
func sanitizeCardField(value string) string {
	var out strings.Builder
	for _, r := range value {
		switch {
		case r == '\x1f' || r == '\n' || r == '\r' || r == '\t':
			out.WriteRune(' ')
		case unicode.IsControl(r):
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

// relativeAge renders an RFC3339 timestamp as a short age ("2h ago"), falling
// back to the month/day this year and the bare date for sessions older than a
// month, so deep history reads as a calendar date rather than "400d ago"; ""
// when the timestamp does not parse, so the card simply omits it. Calendar
// dates are shown in now's location.
func relativeAge(timestamp string, now time.Time) string {
	parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(timestamp))
	if err != nil {
		return ""
	}
	age := now.Sub(parsed)
	switch {
	case age < time.Minute:
		return "now"
	case age < time.Hour:
		return fmt.Sprintf("%dm ago", int(age.Minutes()))
	case age < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(age.Hours()))
	case age <= 30*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(age.Hours()/24))
	}
	parsed = parsed.In(now.Location())
	if parsed.Year() == now.Year() {
		return parsed.Format("Jan _2")
	}
	return parsed.Format("2006-01-02")
}

// handleModelCommand applies a model switch against the ACTIVE provider (the
// picker routes cross-provider selections to switchProviderModel instead).
//
// The returned error reports the same thing switchProviderModel's does: the
// in-session switch committed, but its config write did not. It is not
// redundant with the status text — the picker replaces that text with its own
// applied-notice, so a caller that only read the text would show an unqualified
// success for a selection that will be gone after a restart.
func (m model) handleModelCommand(args string) (model, string, error) {
	args = strings.TrimSpace(args)
	switch strings.ToLower(args) {
	case "":
		return m, m.modelText(args), nil
	case "list", "ls":
		return m, m.modelListText(), nil
	}
	if m.pending {
		return m, "Model\nCannot switch models while a run is active.", nil
	}

	registry, err := modelregistry.DefaultRegistry()
	if err != nil {
		return m, "Model\nFailed to load model catalog: " + err.Error(), nil
	}
	registry = registry.ForProvider(m.providerProfile.CatalogID)
	target, ok := m.resolveModelSwitchTarget(registry, args)
	if !ok {
		return m, "Model\nunknown Zero model " + strconv.Quote(args), nil
	}
	if !config.HasProviderProfile(m.providerProfile) {
		return m, "Model\nNo provider profile is available for TUI model switching.", nil
	}
	if m.newProvider == nil {
		return m, "Model\nProvider rebuild is not available for this TUI session.", nil
	}

	previousProviderName := m.providerName
	previousModel := m.modelName

	nextProfile := m.providerProfile
	if provider, ok := m.activeProviderDescriptor(); ok {
		nextProfile = m.normalizeProfileForProvider(provider)
	}
	nextProfile.Model = target.modelID
	nextProfile, modelNotice := config.WithCurrentModel(nextProfile)
	if modelNotice != "" {
		target = modelSwitchTarget{modelID: nextProfile.Model}
		if entry, ok := registry.Get(nextProfile.Model); ok {
			target.entry = &entry
		}
	}
	// Reload the credential: a stored-key provider's profile carries an empty APIKey
	// (the resolver is pure), so without this the rebuilt provider would send no key.
	nextProfile = m.profileWithCredential(nextProfile)
	metadata, err := providers.ResolveRuntimeMetadata(nextProfile, providers.Options{})
	if err != nil {
		return m, "Model\n" + err.Error(), nil
	}

	if guarded, text, requested := m.requestCompactionBeforeModelSwitch(modelSwitchCompactionRequest{
		TargetModel:         target.modelID,
		TargetProvider:      string(metadata.ProviderKind),
		TargetContextWindow: modelregistry.AgentContextWindow(m.modelContextWindow(target.modelID)),
	}, "Model"); requested {
		return guarded, text, nil
	}

	nextProvider, err := m.newProvider(nextProfile)
	if err != nil {
		return m, "Model\n" + err.Error(), nil
	}
	persisted, persistedName, persistErr := m.persistSelectedModel(nextProfile)
	if persisted {
		// Same reconciliation switchProviderModel does: the manager and picker
		// read models from savedProviders, not from the live profile.
		m.savedProviders = syncSavedProviderModel(m.savedProviders, persistedName, nextProfile.Model)
	}

	m = m.withModelNotice(modelNotice)
	m.providerProfile = nextProfile
	m.provider = nextProvider
	m.providerName = displayValue(nextProfile.Name, string(metadata.ProviderKind))
	// Keep sub-agent child processes on the same provider we just switched to.
	config.SetActiveProviderEnv(nextProfile.Name)
	m.modelName = target.modelID
	m.serviceTier = ""
	// Record the outgoing pair too, not just the destination: otherwise the
	// model a session started on (never itself the target of a recordRecentModel
	// call) would silently drop out of "Recent" the moment you switch away from
	// it once. Recording old-then-new leaves new at the front, with old right
	// behind it. recordRecentModels batches both into a single normalize+persist
	// instead of two separate disk writes for this one switch.
	recent := []config.RecentModelEntry{
		{Provider: previousProviderName, Model: previousModel},
		// Record under m.providerName (the same resolved value recentModelPairsForPicker
		// pins the active row with), not the raw nextProfile.Name: for a provider profile
		// with no Name set, those two diverge and the pinned active row would fail to
		// dedupe against the entry just persisted here, showing the same switch twice.
		{Provider: m.providerName, Model: target.modelID},
	}
	if errors.Is(persistErr, config.ErrLockUnavailable) {
		// The selection write already lost its race for the config lock, which is
		// still held. A second blocking attempt would make one unavailable lock
		// cost two full waits and add a redundant save error to the transcript, so
		// keep the history in session only — the trade switchProviderModel makes.
		// Any OTHER persistence failure (no config file yet, for one) says nothing
		// about this write, which still has its own reason to be attempted.
		m, _ = m.updateRecentModels(recent...)
	} else {
		m = m.recordRecentModels(recent...)
	}
	// Drop a known-unsupported preference, void any profile bookkeeping the
	// drop erased, and re-derive an active profile's per-model effort fill.
	// An explicit preference survives onto a model whose levels are not known.
	// resetEffort reports a dropped preference nothing refilled (shown as a
	// reset to auto).
	var resetEffort bool
	m, resetEffort = m.reconcileEffortForModelSwitch(m.reasoningEfforts())
	effortLine := "effort: " + m.effortDisplay()
	if resetEffort {
		// Preference was dropped: show "auto" (model default applies), not a
		// concrete value that would read as an explicit setting.
		effortLine += " (unsupported preference reset)"
	} else if target.entry != nil {
		if effective := modelregistry.EffectiveReasoningEffort(*target.entry, m.reasoningEffort); effective != modelregistry.ReasoningEffortNone {
			effortLine = "effort: " + string(effective)
		}
	}
	// Compact one-line summary — "<model> · <provider>[ · effort …][ · saved]" —
	// instead of a multi-line model/provider/api/effort/saved block.
	summary := target.modelID + " · " + displayValue(nextProfile.Name, string(metadata.ProviderKind))
	effort := strings.TrimSpace(strings.TrimPrefix(effortLine, "effort: "))
	if resetEffort {
		summary += " · effort auto (reset)"
	} else if effort != "" && effort != "auto" {
		summary += " · effort " + effort
	}
	if persisted {
		summary += " · saved"
	} else if persistErr != nil {
		// Keep the failure reason (e.g. an unwritable config path) so persistence
		// problems stay debuggable from the status line.
		summary += " · not saved (" + persistErr.Error() + ")"
	}
	lines := []string{"Model"}
	if target.notice != "" {
		lines = append(lines, target.notice)
	}
	lines = append(lines, summary)
	if warn := m.visionDropWarning(); warn != "" {
		lines = append(lines, warn)
	}
	return m, strings.Join(lines, "\n"), persistErr
}

// withModelNotice puts the notice of config.WithCurrentModel into the transcript. The
// text that a switch returns is not shown when the switch worked.
func (m model) withModelNotice(notice string) model {
	if notice != "" {
		m.transcript = reduceTranscript(m.transcript, transcriptAction{kind: actionAppendSystem, text: notice})
	}
	return m
}

// switchProviderModel switches the active provider to providerName (one of the
// saved providers) and sets modelID, rebuilding the provider client. The /model
// picker calls this when a model from a non-active provider is chosen, so the
// picker can list every saved provider and switch across them (like a unified
// provider+model selector). The key is loaded from the encrypted store / env.
// The returned bool reports whether the in-session switch committed — callers
// that branch on that outcome (the provider manager) must use it, never the
// display text: UI copy is not a control-flow contract (a refusal quoting a
// provider name could contain any substring, and rewording the success line
// must not change behavior). The returned error reports that the in-session
// switch succeeded but its provider/model transaction was not durably saved.
func (m model) switchProviderModel(providerName, modelID string) (model, string, bool, tea.Cmd, error) {
	if m.pending {
		return m, "Model\nCannot switch providers while a run is active.", false, nil, nil
	}
	if m.newProvider == nil {
		return m, "Model\nProvider rebuild is not available for this TUI session.", false, nil, nil
	}
	target, ok := m.savedProviderByName(providerName)
	if !ok {
		return m, "Model\nunknown provider " + strconv.Quote(providerName), false, nil, nil
	}
	previousProviderName := m.providerName
	previousModel := m.modelName
	target = m.profileWithCredential(target)
	target.Model = strings.TrimSpace(modelID)
	target, modelNotice := config.WithCurrentModel(target)
	descriptor, hasDescriptor := m.descriptorForProfile(target)
	// Gate on the resolved credential, not the APIKeyStored marker: if the stored key
	// was deleted/unreadable the marker can still be set, and building a keyless
	// provider would only fail later with a 401. Local/no-auth providers need no key,
	// and a stored OAuth login (e.g. ChatGPT) is a credential too — the profile stays
	// keyless on purpose so newProvider attaches the bearer resolver + login key.
	if strings.TrimSpace(target.APIKey) == "" && strings.TrimSpace(target.AuthHeaderValue) == "" &&
		(!hasDescriptor || !descriptor.Local) && !oauthLoginAvailable(target) {
		return m, "Model\nprovider " + strconv.Quote(providerName) + " has no usable credential — run setup or `zero auth login " + providerName + "`.", false, nil, nil
	}
	next, err := m.newProvider(target)
	if err != nil {
		return m, "Model\n" + redaction.RedactString(err.Error(), redaction.Options{ExtraSecretValues: []string{target.APIKey}}), false, nil, nil
	}
	m = m.withModelNotice(modelNotice)
	m.provider = next
	m.removedLiveRow = ""
	m.providerProfile = target
	m.providerName = target.Name
	m.modelName = target.Model
	m.serviceTier = ""
	// Exactly like handleModelCommand: a level the destination is known not to
	// have is dropped, and an active profile's fill is derived again.
	var resetEffort bool
	m, resetEffort = m.reconcileEffortForModelSwitch(m.reasoningEfforts())
	// Keep sub-agent child processes on the same provider we just switched to.
	config.SetActiveProviderEnv(target.Name)
	persistNote := ""
	var persistErr error
	persisted := false
	if strings.TrimSpace(m.userConfigPath) != "" {
		// Env-derived providers have no row to update, so they are skipped
		// silently; a failure to write a row that DOES exist is surfaced rather
		// than swallowed, since the session and config.json then disagree.
		// Ownership, not a credential-identity probe: "config.json carries this
		// identity" was true for a project row whose identity a DIFFERENT user
		// row owns, and the switch then pointed activeProvider at that user row
		// and wrote this row's model onto it — a profile with another endpoint
		// that the user never selected.
		owner, err := config.ProviderRowOwnershipAt(m.userConfigPath, config.ProviderProfileNames(m.savedProviders), target.Name)
		switch {
		case err != nil:
			persistErr = err
			persistNote = "\nNote: the switch applies to this session, but config.json could not be read."
		case owner.UserBacked:
			if cfg, err := config.SetActiveProviderModel(m.userConfigPath, owner.PersistedName, target.Model); err != nil {
				persistErr = err
				persistNote = "\nNote: the switch applies to this session, but config.json was not updated."
			} else {
				persisted = true
				// Reconcile the in-memory list the manager and picker read from,
				// or those surfaces keep showing the previous model until restart.
				m.savedProviders = syncSavedProviderModel(m.savedProviders, cfg.ActiveProvider, target.Model)
			}
		case owner.Lookup == config.ProviderNameNotFound:
			// The ordinary case: an environment-derived provider has no
			// config.json row to update at all. Stay silent, same as before —
			// only the surprising outcomes below (shadowed, ambiguous) are worth
			// a note.
		default:
			// Shadowed by a listed sibling, or ambiguous: say so rather than
			// silently writing through a row that only shares the credential
			// identity, or picking one of several at random.
			persistNote = "\nNote: the switch applies to this session only — " + owner.Reason + "."
		}
	}
	recent := []config.RecentModelEntry{
		{Provider: previousProviderName, Model: previousModel},
		{Provider: target.Name, Model: target.Model},
	}
	if persistErr == nil {
		// Record the outgoing pair too — see the matching comment in
		// handleModelCommand for why. Persist history only after the selection
		// transaction succeeds, so one unavailable lock causes one wait.
		m = m.recordRecentModels(recent...)
	} else {
		m, _ = m.updateRecentModels(recent...)
	}
	// Warm discovery for the provider we just switched to, same as Init() does
	// for the provider active at launch — otherwise the context-usage gauge has
	// no window for this provider until /model happens to be opened separately.
	var cmds []tea.Cmd
	if hasDescriptor {
		// Register the request so the result passes the supersession guard even
		// when a /model refresh has advanced the generation since this provider
		// was last requested.
		var discoveryCmd tea.Cmd
		if m, discoveryCmd = m.requestProviderDiscoveryCmd(descriptor, target); discoveryCmd != nil {
			cmds = append(cmds, discoveryCmd)
		}
		if cmd := m.ollamaContextWindowDiscoveryCmd(descriptor, target.BaseURL, target.Model); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	status := fmt.Sprintf("Model\nSwitched to %s · %s", target.Name, target.Model)
	if resetEffort {
		status += " · effort auto (reset)"
	}
	if persisted {
		status += " · saved"
	} else if persistErr != nil {
		status += " · not saved (" + redaction.RedactString(persistErr.Error(), redaction.Options{}) + ")"
	}
	status += persistNote
	if warn := m.visionDropWarning(); warn != "" {
		status += "\n" + warn
	}
	return m, status, true, tea.Batch(cmds...), persistErr
}

// profileWithCredential fills a profile's APIKey for provider construction the same
// way the runtime resolves it: a stored key (encrypted credstore), then an env var.
// The config resolver is pure (no secret I/O), so a stored-key profile carries an
// empty APIKey until this runs — every place that rebuilds the provider (model
// switch, provider switch) must call this or the request goes out with no key.
//
// A stored OAuth bearer is deliberately NOT copied into APIKey: an inline key makes
// HasConfiguredCredential true, which strips the OAuth login candidates at build
// time, so newProvider would construct the client without the bearer resolver and
// login key — for ChatGPT (Codex) that drops the `chatgpt-account-id` header and
// token refresh, 401-ing every call. Keyless is the correct shape for a token-login
// profile; newProvider resolves the login itself.
func (m model) profileWithCredential(profile config.ProviderProfile) config.ProviderProfile {
	if strings.TrimSpace(profile.APIKey) == "" {
		if store, err := m.providerKeyStore(); err == nil {
			profile = config.ApplyStoredAPIKey(profile, store)
		}
	}
	if strings.TrimSpace(profile.APIKey) == "" && strings.TrimSpace(profile.APIKeyEnv) != "" {
		profile.APIKey = strings.TrimSpace(os.Getenv(profile.APIKeyEnv))
	}
	return profile
}

// providerKeyStore opens the credential store co-located with THIS session's
// config path — the store every TUI write path (SecureProviderProfile capture,
// rename migration, delete) uses. Reading from the default-path store instead
// makes a stored key invisible whenever userConfigPath is non-default, so the
// switch gate rejects a provider whose key is right there beside its config.
// Ephemeral sessions without a config path fall back to the default store.
func (m model) providerKeyStore() (*credstore.Store, error) {
	return providerKeyStoreForPath(m.userConfigPath)
}

func providerKeyStoreForPath(configPath string) (*credstore.Store, error) {
	if strings.TrimSpace(configPath) != "" {
		return config.ProviderKeyStoreAt(filepath.Dir(configPath))
	}
	return config.ProviderKeyStore()
}

// oauthLoginAvailable reports whether a stored OAuth login exists for any of the
// profile's login candidates — the SAME candidate set the runtime bearer resolver
// uses (profile name, then catalog id, only for keyless profiles), so the switch
// gate and the runtime can never disagree about whether a login counts.
func oauthLoginAvailable(profile config.ProviderProfile) bool {
	_, ok := oauthLoginName(profile)
	return ok
}

// oauthLoginName resolves WHICH stored login serves this profile — the same
// FirstStored selection the runtime makes. User-facing hints must name this
// entry, not the profile: after a rename ({name:"codex", catalogID:"chatgpt"})
// the token lives under the catalog id, and `zero auth logout codex` would
// delete nothing while the real login stays behind.
func oauthLoginName(profile config.ProviderProfile) (string, bool) {
	candidates := profile.OAuthLoginCandidates()
	if len(candidates) == 0 {
		return "", false
	}
	store, err := oauth.NewStore(oauth.StoreOptions{})
	if err != nil {
		return "", false
	}
	_, key, ok := oauth.FirstStored(store, candidates)
	if !ok {
		return "", false
	}
	return strings.TrimPrefix(key, oauth.KeyPrefixProvider), true
}

// activeProviderRowName is the saved-row spelling this session actually runs on.
// A removed row keeps its identity until a provider switch. Otherwise use
// sessionRowName: exact first, sole identity match otherwise,
// so every "is this the provider I am on?" comparison uses one value instead of
// each caller re-deciding what "active" means from a credential identity.
func (m model) activeProviderRowName() string {
	if m.removedLiveRow != "" {
		return m.removedLiveRow
	}
	return sessionRowName(m.providerName, m.savedProviders)
}

// savedProviderByName resolves a provider spelling to its saved profile through
// the ONE shared rule (config.LookupProviderName): an exact spelling wins
// outright, a credential-identity match is accepted only when exactly one saved
// row carries that identity, and several rows are AMBIGUOUS rather than
// first-match.
//
// First-match was the defect: with saved "Target" and "target" resolved side by
// side, a lookup for either spelling returned whichever row came first, so a
// model chosen under one endpoint could be applied to the other. The rule also
// stays off strings.EqualFold on purpose — EqualFold folds "s" and Unicode
// long-s "ſ" together while the credential store keeps them separate, so folding
// here could hand back a different provider's profile and reach its secret.
func (m model) savedProviderByName(name string) (config.ProviderProfile, bool) {
	resolved, lookup := config.LookupProviderName(config.ProviderProfileNames(m.savedProviders), name)
	if lookup.Resolved() {
		for _, profile := range m.savedProviders {
			if strings.TrimSpace(profile.Name) == resolved {
				return profile, true
			}
		}
	}
	if lookup == config.ProviderNameAmbiguous {
		// Say nothing rather than guess: the caller falls back to the active
		// provider, which is a visible outcome, instead of silently writing
		// through one of several rows.
		return config.ProviderProfile{}, false
	}
	if _, live := config.LookupProviderName([]string{m.providerProfile.Name}, name); live.Resolved() {
		return m.providerProfile, true
	}
	return config.ProviderProfile{}, false
}

// persistSelectedModel writes profile's model to its config.json row and
// returns the EXACT row spelling it wrote to, so the caller can mirror the same
// change into savedProviders with syncSavedProviderModel rather than re-deriving
// the row from the session's spelling.
func (m model) persistSelectedModel(profile config.ProviderProfile) (bool, string, error) {
	path := strings.TrimSpace(m.userConfigPath)
	if path == "" {
		return false, "", nil
	}
	name := strings.TrimSpace(profile.Name)
	if name == "" {
		return false, "", nil
	}
	model := strings.TrimSpace(profile.Model)
	if model == "" {
		return false, "", nil
	}
	// Provenance, not a credential-identity probe. "config.json carries this
	// identity" was true for a project row whose identity a DIFFERENT user row
	// owns, and the model was then persisted onto that user row — a profile the
	// user never selected, with its own endpoint. Ownership consults the siblings
	// the session resolved, which is what tells those two cases apart, and
	// PersistedName is the exact spelling SetProviderModel needs (a case
	// difference would otherwise make the write a silent no-op).
	owner, err := config.ProviderRowOwnershipAt(path, config.ProviderProfileNames(m.savedProviders), name)
	if err != nil {
		return false, "", err
	}
	if !owner.UserBacked {
		// Project- and environment-derived rows have no config.json row of their
		// own; the model change stays in this session.
		return false, "", nil
	}
	exactName := owner.PersistedName
	if _, err := config.SetProviderModel(path, exactName, model); err != nil {
		return false, "", err
	}
	return true, exactName, nil
}

type modelSwitchTarget struct {
	modelID string
	entry   *modelregistry.ModelEntry
	notice  string
}

func (m model) resolveModelSwitchTarget(registry modelregistry.Registry, args string) (modelSwitchTarget, bool) {
	entry, notice, ok := registry.ResolveWithFallback(args)
	if ok {
		return modelSwitchTarget{
			modelID: entry.NameFor(args),
			entry:   &entry,
			notice:  notice,
		}, true
	}
	if provider, ok := m.activeProviderDescriptor(); ok {
		discovered, _ := m.discoveredModelsForActiveRoute()
		for _, candidate := range providerModelSwitchCandidates(provider.ID, args) {
			for _, model := range discovered {
				if strings.EqualFold(model.ID, candidate) {
					return modelSwitchTarget{modelID: model.ID}, true
				}
			}
			for _, model := range providermodelcatalog.Models(provider) {
				if strings.EqualFold(model.ID, candidate) {
					return modelSwitchTarget{modelID: model.ID}, true
				}
			}
		}
		if genericProviderCatalogID(provider.ID) && strings.TrimSpace(args) != "" {
			return modelSwitchTarget{modelID: strings.TrimSpace(args)}, true
		}
	}
	return modelSwitchTarget{}, false
}

// providerModelSwitchCandidates preserves provider-owned model IDs while
// accepting the models.dev OpenAI namespace for ChatGPT subscription models.
// The ChatGPT backend itself publishes bare model IDs (for example,
// "gpt-5.6-sol"); gateway providers may legitimately require "openai/..."
// as part of their model ID, so the alias is deliberately provider-specific.
func providerModelSwitchCandidates(providerID string, input string) []string {
	requested := strings.TrimSpace(input)
	candidates := []string{requested}
	const openAIPrefix = "openai/"
	if providercatalog.NormalizeID(providerID) != "chatgpt" || len(requested) <= len(openAIPrefix) || !strings.EqualFold(requested[:len(openAIPrefix)], openAIPrefix) {
		return candidates
	}
	if bare := strings.TrimSpace(requested[len(openAIPrefix):]); bare != "" {
		candidates = append(candidates, bare)
	}
	return candidates
}

func (m model) requestCompactionBeforeModelSwitch(request modelSwitchCompactionRequest, title string) (model, string, bool) {
	if modelSwitchCompactionGuard == nil {
		return m, "", false
	}
	request.CurrentModel = m.modelName
	request.CurrentProvider = m.providerName
	request.CurrentContextWindow = m.modelContextWindow(m.modelName)
	request.EstimatedTokens = estimateTranscriptTokens(m.transcript)
	request.SessionEventCount = len(m.sessionEvents)
	request.CompactRequests = m.compactRequests

	decision := modelSwitchCompactionGuard.BeforeModelSwitch(request)
	if !decision.RequestCompaction {
		return m, "", false
	}

	m.compactRequests++
	lines := []string{
		title,
		"Context compaction requested before switching models.",
		"The active model/provider is unchanged until compaction can run.",
		"from model: " + displayValue(request.CurrentModel, "none"),
		"to model: " + displayValue(request.TargetModel, "none"),
	}
	if request.TargetProvider != "" {
		lines = append(lines, "target provider: "+request.TargetProvider)
	}
	if reason := strings.TrimSpace(decision.Reason); reason != "" {
		lines = append(lines, "reason: "+reason)
	}
	lines = append(lines, "compaction: "+m.compactionStatus())
	return m, strings.Join(lines, "\n"), true
}

func apiKeyState(set bool) string {
	if set {
		return "set"
	}
	return "not set"
}
