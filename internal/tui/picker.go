package tui

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Twigpine/zero/internal/agentsessions"
	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/modelregistry"
	"github.com/Twigpine/zero/internal/notify"
	"github.com/Twigpine/zero/internal/providercatalog"
	"github.com/Twigpine/zero/internal/providermodelcatalog"
	"github.com/Twigpine/zero/internal/providermodeldiscovery"
	"github.com/Twigpine/zero/internal/providers"
)

// pickerKind identifies which command a picker selection feeds back into.
type pickerKind int

const (
	pickerModel pickerKind = iota
	pickerEffort
	pickerSession
	pickerTheme
	pickerSkill
	pickerSTTModel
	pickerSTTDownload
	pickerPet
	pickerNotify
)

// pickerItem is one selectable row: Label is shown, Value is passed to the
// underlying command handler when chosen. Meta is the optional right-aligned
// readout (ctx window · capabilities); the dot flags mark provider locality
// for model rows (accent = remote, blue = local). Detail is an optional faint
// second line under the row (project · model · size for sessions), rendered
// only on medium-and-wider tiers where the extra line reads cleanly.
type pickerItem struct {
	Group  string
	Label  string
	Value  string
	Meta   string
	Detail string
	// Tab is the tab-strip bucket this item belongs to, for pickers that show
	// one (see commandPicker.tabs). Empty means the item only ever appears
	// under "All". Distinct from Group, which renders as an inline header:
	// a tabbed picker shows one bucket at a time instead of stacking them.
	Tab      string
	Provider string // display tag (catalog id / locality)
	// OwnerProvider is the saved provider profile name a model belongs to, so the
	// /model picker can switch providers when a model from a non-active provider is
	// chosen. Empty for non-model items.
	OwnerProvider string
	// OwnerLabel names the provider Enter will actually use for a row in a
	// mixed-provider group (Recent, Favorites), whose section header cannot
	// convey it. Empty for provider-grouped rows.
	OwnerLabel string
	// OwnerNumber distinguishes abbreviated names, even when their visible
	// suffixes coincide. It is the saved-profile position (1-based).
	OwnerNumber int
	Remote      bool
	Local       bool
	Favorite    bool
	// ForeignSource binds a /resume picker row to the exact transcript indexed
	// for that row. Manual <agent>:<id> input leaves it nil and resolves at import.
	ForeignSource *agentsessions.ForeignSession
}

// commandPicker is a generic single-select overlay reused by /model and /effort
// (invoked with no argument). It owns only list state; the chosen
// value is applied through the existing command handlers.
type commandPicker struct {
	kind     pickerKind
	title    string
	items    []pickerItem
	allItems []pickerItem
	query    string
	selected int
	// loading marks a picker still fetching its rows (e.g. the STT model list from
	// GitHub): the overlay shows a "fetching…" line instead of "no matching items".
	loading bool
	// tabs is the tab strip across the top of the overlay, cycled with Tab.
	// tabs[0] is always "All" and matches every item; the rest are matched
	// against pickerItem.Tab. Empty means this picker has no tab strip, which is
	// every picker but /resume.
	tabs      []string
	activeTab int
	// sessionRequest is the discovery request that a /resume picker shows.
	sessionRequest *sessionPickerRequest
}

const pickerTabAll = "All"

// hasTabs reports whether this picker draws a tab strip. One entry means "All"
// and nothing else, which is not worth a row of chrome.
func (p *commandPicker) hasTabs() bool {
	return p != nil && len(p.tabs) > 1
}

// cycleTab moves to the next/previous tab and re-filters. The query is kept:
// switching tabs while searching is a narrowing, not a reset.
func (p *commandPicker) cycleTab(delta int) {
	if !p.hasTabs() {
		return
	}
	count := len(p.tabs)
	p.activeTab = ((p.activeTab+delta)%count + count) % count
	p.selected = 0
	p.applyQuery()
}

// activeTabName is the currently selected tab, or "All" when there is no strip.
func (p *commandPicker) activeTabName() string {
	if !p.hasTabs() || p.activeTab < 0 || p.activeTab >= len(p.tabs) {
		return pickerTabAll
	}
	return p.tabs[p.activeTab]
}

// matchesActiveTab reports whether an item belongs in the current tab.
func (p *commandPicker) matchesActiveTab(item pickerItem) bool {
	tab := p.activeTabName()
	if tab == pickerTabAll {
		return true
	}
	return strings.EqualFold(item.Tab, tab)
}

func (p *commandPicker) move(delta int) {
	n := len(p.items)
	if n == 0 {
		return
	}
	p.selected = ((p.selected+delta)%n + n) % n
}

func (p *commandPicker) current() (pickerItem, bool) {
	if p.selected < 0 || p.selected >= len(p.items) {
		return pickerItem{}, false
	}
	return p.items[p.selected], true
}

func (p *commandPicker) appendQuery(runes []rune) {
	for _, r := range runes {
		if r < 32 {
			continue
		}
		p.query += string(r)
	}
	p.applyQuery()
}

func (p *commandPicker) deleteQueryRune() {
	if p.query == "" {
		return
	}
	runes := []rune(p.query)
	p.query = string(runes[:len(runes)-1])
	p.applyQuery()
}

func (p *commandPicker) applyQuery() {
	source := p.allItems
	if len(source) == 0 {
		source = p.items
	}
	// The tab narrows the candidate set BEFORE the query ranks it, so both the
	// empty-query path and the scored path below see the same rows. Filtering
	// only inside the scored branch would make an empty search box show every
	// tab's items — the exact moment the strip needs to be trusted.
	if p.hasTabs() {
		narrowed := make([]pickerItem, 0, len(source))
		for _, item := range source {
			if p.matchesActiveTab(item) {
				narrowed = append(narrowed, item)
			}
		}
		source = narrowed
	}
	query := strings.ToLower(strings.TrimSpace(p.query))
	if query == "" {
		p.items = append([]pickerItem{}, source...)
		p.selected = clampInt(p.selected, 0, maxInt(0, len(p.items)-1))
		return
	}

	// Rank matches (exact < prefix < contains < subsequence) instead of a flat
	// substring filter, so the closest match to "sonnet 4.5" lands at the top
	// rather than buried behind scrolling. Groups stay contiguous — a group is
	// ordered by its best-matching item and never split into two header blocks —
	// so the grouped model picker still renders one header per provider.
	type entry struct {
		item  pickerItem
		score int
		order int
	}
	groupFirst := map[string]int{}
	groupBest := map[string]int{}
	entries := make([]entry, 0, len(source))
	for index, item := range source {
		score, ok := scorePickerItem(item, query)
		if !ok {
			continue
		}
		if _, seen := groupFirst[item.Group]; !seen {
			groupFirst[item.Group] = index
		}
		if best, seen := groupBest[item.Group]; !seen || score < best {
			groupBest[item.Group] = score
		}
		entries = append(entries, entry{item: item, score: score, order: index})
	}
	sort.SliceStable(entries, func(a, b int) bool {
		ga, gb := entries[a].item.Group, entries[b].item.Group
		if ga != gb {
			// Most-relevant group first; ties keep original group appearance order so
			// a group is never scattered across the list.
			if groupBest[ga] != groupBest[gb] {
				return groupBest[ga] < groupBest[gb]
			}
			return groupFirst[ga] < groupFirst[gb]
		}
		// Within a group: best match first, then original order.
		if entries[a].score != entries[b].score {
			return entries[a].score < entries[b].score
		}
		return entries[a].order < entries[b].order
	})
	filtered := make([]pickerItem, 0, len(entries))
	for _, e := range entries {
		filtered = append(filtered, e.item)
	}
	p.items = filtered
	p.selected = 0
}

// scorePickerItem ranks an item against a lowercased query; lower is better, and
// ok is false when it doesn't match at all. Tiers mirror scoreFileSuggestion:
// exact/prefix/contains on the label (what the user reads) beat matches deeper in
// the joined haystack, and a fuzzy subsequence is the last-resort match.
func scorePickerItem(item pickerItem, query string) (int, bool) {
	label := strings.ToLower(item.Label)
	hay := strings.ToLower(strings.Join([]string{item.Group, item.Label, item.Value, item.Meta, item.Detail}, " "))
	switch {
	case label == query:
		return 0, true
	case strings.HasPrefix(label, query):
		return 20, true
	case strings.Contains(label, query):
		return 40, true
	case strings.HasPrefix(hay, query):
		return 60, true
	case strings.Contains(hay, query):
		return 80, true
	default:
		if gap, ok := fuzzySubsequenceGap(hay, query); ok {
			return 120 + gap, true
		}
		return 0, false
	}
}

// newModelPicker lists active (non-deprecated) models, preselecting the active
// one. Returns nil when the catalog is unavailable so the caller falls back to
// the plain status text.
func (m model) newModelPicker() *commandPicker {
	registry, err := modelregistry.DefaultRegistry()
	if err != nil {
		return nil
	}
	activeModel := strings.TrimSpace(m.modelName)
	activeProvider := strings.TrimSpace(m.providerName)
	recent := []pickerItem{}
	for _, pair := range m.recentModelPairsForPicker() {
		recent = append(recent, m.modelPickerRecentItem(registry, pair.Provider, pair.Model))
	}
	catalog := []pickerItem{}
	// List every saved provider's models, grouped per provider (one contiguous
	// section each), so /model shows all configured providers and you can switch
	// across them. Dedup by group so two profiles resolving to the same provider
	// don't produce a repeated section.
	seenGroup := map[string]bool{}
	for _, profile := range m.modelPickerProviders() {
		descriptor, hasDescriptor := m.descriptorForProfile(profile)
		group := modelPickerProviderGroup(profile, descriptor, hasDescriptor)
		if seenGroup[group] {
			continue
		}
		seenGroup[group] = true
		catalog = append(catalog, m.savedProviderModelPickerItems(profile, activeProvider, activeModel)...)
	}
	if len(catalog) == 0 {
		// No saved providers resolved any models: fall back to the full registry.
		// Only skip the active model when the entry's own provider also matches the
		// active provider — a different provider offering the same model id is a
		// distinct, independently selectable row (same provider-aware de-dup this
		// PR applies everywhere else), not a duplicate of the pinned "Recent" row.
		for _, entry := range registry.List(modelregistry.ListOptions{}) {
			if entry.ID == activeModel && (activeProvider == "" || strings.EqualFold(string(entry.Provider), activeProvider)) {
				continue
			}
			catalog = append(catalog, registryModelPickerItem(entry, "Catalog"))
		}
	}
	items := m.assembleModelPickerItems(recent, catalog)
	if len(items) == 0 {
		return nil
	}
	return &commandPicker{kind: pickerModel, title: "Choose a model", items: items, allItems: append([]pickerItem{}, items...), selected: 0}
}

// newSkillPicker lists the installed skills for browse-and-run: type to filter,
// arrow keys to select, Enter runs the chosen skill immediately. Selection is by
// the skill's EXACT name (item.Value), so even skills the slash path cannot
// reach — names shadowed by a builtin or user command, or names that don't fit
// a slash token — are runnable here: picking from the Skills picker is
// unambiguous. Returns nil when no skills are installed (the caller falls back
// to the install-hint card).
func (m model) newSkillPicker() *commandPicker {
	installed := m.installedSkills()
	items := make([]pickerItem, 0, len(installed))
	for _, skill := range installed {
		name := strings.TrimSpace(skill.Name)
		if name == "" {
			continue
		}
		label := name
		if slash := skillSlashName(name); slash != "" {
			// Show the slash form where one exists — it doubles as documentation
			// of the direct "/name [args]" invocation.
			label = "/" + slash
		}
		items = append(items, pickerItem{Label: label, Value: name, Meta: strings.TrimSpace(skill.Description)})
	}
	if len(items) == 0 {
		return nil
	}
	return &commandPicker{kind: pickerSkill, title: "pick a skill · ⏎ fills /name — add your request", items: items, allItems: append([]pickerItem{}, items...), selected: 0}
}

// modelPickerProviders returns the providers to list in /model: all saved
// providers, falling back to the active profile when none were threaded in.
func (m model) modelPickerProviders() []config.ProviderProfile {
	if len(m.savedProviders) > 0 {
		return m.savedProviders
	}
	if config.HasProviderProfile(m.providerProfile) {
		return []config.ProviderProfile{m.providerProfile}
	}
	return nil
}

// savedProviderModelPickerItems lists one saved provider's models as a group,
// tagging each with the owning provider so selection can switch providers. The
// active provider prefers its live-discovered models when available.
func (m model) savedProviderModelPickerItems(profile config.ProviderProfile, activeProvider, activeModel string) []pickerItem {
	providerName := strings.TrimSpace(profile.Name)
	isActive := providerName != "" && strings.EqualFold(providerName, activeProvider)
	descriptor, hasDescriptor := m.descriptorForProfile(profile)
	group := modelPickerProviderGroup(profile, descriptor, hasDescriptor)

	endpointKey := providerEndpointKey(profile, descriptor)
	var discovered []providermodeldiscovery.Model
	if endpointKey != "" {
		discovered = m.modelPickerLiveByProvider[endpointKey]
	}
	if len(discovered) == 0 && hasDescriptor && !genericProviderCatalogID(descriptor.ID) &&
		(descriptor.ID != "chatgpt" || strings.TrimSpace(profile.Name) == "") {
		discovered = m.modelPickerLiveByProvider[descriptor.ID]
	}

	var raw []pickerItem
	switch {
	case len(discovered) > 0:
		for _, model := range discovered {
			if strings.TrimSpace(model.ID) == "" {
				continue
			}
			raw = append(raw, discoveredModelPickerItem(descriptor, model, group))
		}
	case hasDescriptor && descriptor.Local:
		// Local providers (e.g. Ollama) only have the models you've actually pulled.
		// Never fall back to the static catalog — that would list models you don't
		// have. Until live discovery returns them, this provider shows no rows.
	case hasDescriptor:
		for _, model := range providermodelcatalog.Models(descriptor) {
			if strings.TrimSpace(model.ID) == "" {
				continue
			}
			raw = append(raw, providerModelPickerItem(descriptor, model, group))
		}
	default:
		// Custom provider without a catalog: surface its single configured model.
		if mdl := strings.TrimSpace(profile.Model); mdl != "" {
			raw = append(raw, pickerItem{Label: modelPickerDisplayName(mdl, ""), Value: mdl})
		}
	}

	out := make([]pickerItem, 0, len(raw))
	for _, item := range raw {
		// The active model is already shown under "Recent" for the active provider.
		if isActive && item.Value == activeModel {
			continue
		}
		item.Group = group
		item.OwnerProvider = providerName
		out = append(out, item)
	}
	return out
}

// descriptorForProfile resolves a profile's catalog descriptor the same way the
// active provider is resolved — by CatalogID, then base URL, then a synthesized
// custom descriptor, then name/kind candidates — so every saved provider (not just
// the active one) lists its models.
func (m model) descriptorForProfile(profile config.ProviderProfile) (providercatalog.Descriptor, bool) {
	if descriptor, ok := providercatalog.Get(profile.CatalogID); ok && !genericProviderCatalogID(descriptor.ID) {
		return descriptor, true
	}
	if descriptor, ok := providerDescriptorByBaseURL(profile.BaseURL); ok {
		return descriptor, true
	}
	if descriptor, ok := customProviderDescriptorForProfile(profile); ok {
		return descriptor, true
	}
	for _, candidate := range []string{profile.Name, profile.Provider, string(profile.ProviderKind)} {
		if descriptor, ok := providercatalog.Get(candidate); ok {
			return descriptor, true
		}
	}
	return providercatalog.Descriptor{}, false
}

func modelPickerProviderGroup(profile config.ProviderProfile, descriptor providercatalog.Descriptor, hasDescriptor bool) string {
	if hasDescriptor && strings.TrimSpace(descriptor.Name) != "" {
		return descriptor.Name
	}
	if name := strings.TrimSpace(profile.Name); name != "" {
		return name
	}
	return "Provider"
}

func (m model) openModelPicker() (model, tea.Cmd) {
	picker := m.newModelPicker()
	if picker == nil {
		return m, nil
	}
	m.picker = picker
	m.clearModelPickerLoadState()
	// Live-discover every usable provider's real models in the background. The list
	// shows immediately from the static catalog and each provider's section refreshes
	// as its discovery returns — no blocking overlay.
	return m.modelPickerDiscoveryCmds()
}

// modelPickerDiscoveryKey names the cache and request-tracking slot a discovery
// result belongs to: the endpoint/profile key, or the catalog ID without one.
func modelPickerDiscoveryKey(endpointKey, providerID string) string {
	return firstProviderDisplayValue(endpointKey, providerID)
}

// requestModelPickerDiscovery starts a new refresh generation and records it
// for every key about to be refreshed, so results for keys this refresh does
// not touch keep their own pending request.
func (m model) requestModelPickerDiscovery(keys ...string) model {
	m.modelPickerDiscoveryGeneration++
	requests := make(map[string]int, len(m.modelPickerDiscoveryRequests)+len(keys))
	for k, v := range m.modelPickerDiscoveryRequests {
		requests[k] = v
	}
	for _, key := range keys {
		requests[key] = m.modelPickerDiscoveryGeneration
	}
	m.modelPickerDiscoveryRequests = requests
	return m
}

// modelPickerDiscoveryCmds dispatches a live model-discovery command for each
// usable provider (deduped by endpoint key), so /model shows the same real
// models the provider-setup wizard discovers. The returned model records the
// request for each dispatched key.
func (m model) modelPickerDiscoveryCmds() (model, tea.Cmd) {
	type request struct {
		descriptor providercatalog.Descriptor
		profile    config.ProviderProfile
	}
	var requests []request
	var keys []string
	seen := map[string]bool{}
	for _, profile := range m.modelPickerProviders() {
		descriptor, ok := m.descriptorForProfile(profile)
		if !ok {
			continue
		}
		key := modelPickerDiscoveryKey(providerEndpointKey(profile, descriptor), descriptor.ID)
		if seen[key] {
			continue
		}
		seen[key] = true
		requests = append(requests, request{descriptor: descriptor, profile: profile})
		keys = append(keys, key)
	}
	if len(requests) == 0 {
		return m, nil
	}
	m = m.requestModelPickerDiscovery(keys...)
	cmds := []tea.Cmd{}
	for _, req := range requests {
		if cmd := m.modelPickerProviderDiscoveryCmd(req.descriptor, req.profile); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	if len(cmds) == 0 {
		return m, nil
	}
	return m, tea.Batch(cmds...)
}

// requestProviderDiscoveryCmd registers a fresh request for one provider and
// returns its discovery command. Every caller that can return the updated model
// must use this, or the result arrives stamped with a generation the guard in
// Update never saw and is dropped as stale.
func (m model) requestProviderDiscoveryCmd(descriptor providercatalog.Descriptor, profile config.ProviderProfile) (model, tea.Cmd) {
	m = m.requestModelPickerDiscovery(modelPickerDiscoveryKey(providerEndpointKey(profile, descriptor), descriptor.ID))
	return m, m.modelPickerProviderDiscoveryCmd(descriptor, profile)
}

// modelPickerProviderDiscoveryCmd discovers one provider's live models, resolving
// its credential the same way the wizard does: a stored/inline/env key, or a stored
// OAuth bearer for token-login providers (e.g. xAI). It stamps the current
// generation without registering a request; Init has no model to return, so its
// warm-up carries generation 0 and loses to any registered request for the same
// key, however late it finishes.
func (m model) modelPickerProviderDiscoveryCmd(descriptor providercatalog.Descriptor, profile config.ProviderProfile) tea.Cmd {
	authed := profile
	if store, err := m.providerKeyStore(); err == nil {
		authed = config.ApplyStoredAPIKey(authed, store)
	}
	key := strings.TrimSpace(authed.APIKey)
	if key == "" && strings.TrimSpace(authed.APIKeyEnv) != "" {
		key = strings.TrimSpace(os.Getenv(authed.APIKeyEnv))
	}
	needOAuth := key == "" && descriptor.OAuth && !descriptor.OAuthMintsKey
	discover := m.discoverProviderModels
	if discover == nil {
		discoveryOptions := m.modelPickerDiscoveryOptions(authed)
		discover = func(ctx context.Context, p config.ProviderProfile) ([]providermodeldiscovery.Model, error) {
			return providermodeldiscovery.DiscoverCatalog(ctx, descriptor, p, discoveryOptions)
		}
	}
	providerID := descriptor.ID
	endpointKey := providerEndpointKey(profile, descriptor)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, 8*time.Second)
		defer cancel()
		k := key
		if needOAuth {
			if resolved := oauthStoredToken(ctx, providerID); resolved != "" {
				k = resolved
			}
		}
		discoveryProfile := providerWizardDiscoveryProfile(descriptor, k, authed.BaseURL)
		discoveryProfile.Name = authed.Name
		models, err := discover(ctx, discoveryProfile)
		return modelPickerModelsDiscoveredMsg{
			providerID:  providerID,
			endpointKey: endpointKey,
			models:      models,
			err:         err,
			secrets:     []string{k, authed.APIKey, authed.AuthHeaderValue},
			generation:  m.modelPickerDiscoveryGeneration,
		}
	}
}

// modelListDiscoveryCmd refreshes the active account before printing /model list.
// The popup and text command share both the discovery path and its cached results.
// Only the active account's request is renewed; other accounts' pending picker
// results stay valid.
func (m model) modelListDiscoveryCmd() (model, tea.Cmd) {
	descriptor, ok := m.activeProviderDescriptor()
	if !ok || !config.HasProviderProfile(m.providerProfile) {
		return m, nil
	}
	m, cmd := m.requestProviderDiscoveryCmd(descriptor, m.providerProfile)
	if cmd == nil {
		return m, nil
	}
	return m, func() tea.Msg {
		msg := cmd().(modelPickerModelsDiscoveredMsg)
		msg.showList = true
		return msg
	}
}

type modelDiscoveryStatus struct {
	hasModels bool
	failure   string
}

func (s modelDiscoveryStatus) source() string {
	switch {
	case !s.hasModels:
		return "fallback suggestions (unverified)"
	case s.failure != "":
		return "previously discovered models"
	default:
		return "live provider discovery"
	}
}

// The picker and /model list must agree when a failed refresh leaves cached models.
func (m model) discoveryStatusForProfile(profile config.ProviderProfile, descriptor providercatalog.Descriptor) modelDiscoveryStatus {
	key := providerEndpointKey(profile, descriptor)
	status := modelDiscoveryStatus{
		hasModels: len(m.modelPickerLiveByProvider[key]) > 0,
		failure:   m.modelPickerErrorsByProvider[key],
	}
	if descriptor.ID != "chatgpt" || strings.TrimSpace(profile.Name) == "" {
		if status.failure == "" {
			status.failure = m.modelPickerErrorsByProvider[descriptor.ID]
		}
		status.hasModels = status.hasModels || len(m.modelPickerLiveByProvider[descriptor.ID]) > 0
	}
	return status
}

// The caller supplies only profiles that its refresh action can refresh.
func (m model) modelPickerDiscoveryNotices(profiles []config.ProviderProfile, refreshAction string) []string {
	var notices []string
	if status := strings.TrimSpace(m.modelPickerLoadError); status != "" {
		notices = append(notices, status)
	}
	for _, profile := range profiles {
		descriptor, ok := m.descriptorForProfile(profile)
		if !ok {
			continue
		}
		status := m.discoveryStatusForProfile(profile, descriptor)
		label := firstProviderDisplayValue(profile.Name, descriptor.Name)
		if status.failure != "" {
			notices = append(notices, fmt.Sprintf("%s: %s; refresh failed: %s. %s to retry.", label, status.source(), status.failure, refreshAction))
		} else if descriptor.ID == "chatgpt" && !status.hasModels {
			notices = append(notices, label+": "+status.source()+". "+refreshAction+" to refresh.")
		}
	}
	return notices
}

func (m model) modelPickerDiscoveryOptions(profile config.ProviderProfile) providermodeldiscovery.Options {
	oauthResolver, loginKey := providers.OAuthLoginForProfile(profile)
	return providermodeldiscovery.Options{
		OAuthResolver:        oauthResolver,
		CodexAccountResolver: providers.CodexAccountResolverForLogin(loginKey),
		UserAgent:            m.userAgent,
	}
}

func (m model) modelPickerIsLoading() bool {
	return m.picker != nil && m.picker.kind == pickerModel && m.modelPickerLoading
}

func (m *model) clearModelPickerLoadState() {
	m.modelPickerLoading = false
	m.modelPickerLoadingProviderID = ""
	m.modelPickerLoadError = ""
}

// pickerItemDedupKey identifies a picker row for cross-group de-duplication.
// Rows tagged with an owning provider are keyed by provider+model, not model
// id alone — the same model id can be offered by multiple providers (e.g. a
// model name available from both a direct provider and an OpenAI-compatible
// gateway), and those are distinct, independently selectable rows.
func pickerItemDedupKey(item pickerItem) string {
	if owner := strings.TrimSpace(item.OwnerProvider); owner != "" {
		return strings.ToLower(owner) + "\x00" + item.Value
	}
	return item.Value
}

// modelPickerSwitchOwner returns the saved provider that choosing item switches
// to, or "" when the model is applied to the active provider: the owner is
// blank, is the active provider, or (registry-fallback / stale-history rows
// after a rename or removal) no longer resolves to a saved provider.
func (m model) modelPickerSwitchOwner(item pickerItem) string {
	owner := strings.TrimSpace(item.OwnerProvider)
	if owner == "" || strings.EqualFold(owner, strings.TrimSpace(m.providerName)) {
		return ""
	}
	if _, ok := m.savedProviderByName(owner); !ok {
		return ""
	}
	return owner
}

// modelPickerEffectiveOwner names the provider choosing item will use, so a
// row's owner label never promises a provider that selection falls back from.
func (m model) modelPickerEffectiveOwner(item pickerItem) string {
	if owner := m.modelPickerSwitchOwner(item); owner != "" {
		return owner
	}
	return strings.TrimSpace(m.providerName)
}

func (m model) assembleModelPickerItems(recent []pickerItem, catalog []pickerItem) []pickerItem {
	result := []pickerItem{}
	// Favorites keep the pre-provider-aware semantics: one row per favorited
	// model ID, regardless of how many providers offer it. Track seen favorite
	// model IDs by Value alone so a model favorited once doesn't surface twice
	// just because it's in multiple provider catalogs.
	favoriteSeen := map[string]bool{}
	addFavorites := func(items []pickerItem) {
		for _, item := range items {
			if item.Value == "" || !m.favoriteModels[item.Value] || favoriteSeen[item.Value] {
				continue
			}
			item.Group = "Favorites"
			item.Favorite = true
			item.OwnerLabel = m.modelPickerEffectiveOwner(item)
			result = append(result, item)
			favoriteSeen[item.Value] = true
		}
	}
	addFavorites(recent)
	addFavorites(catalog)
	// Recent and Catalog use the provider-aware de-dup key so the same model ID
	// offered by different providers shows as distinct, independently selectable
	// rows. They still skip any model ID already surfaced under Favorites, so a
	// favorited model doesn't appear in a second group (preserving the prior
	// "favorited models are hidden from the rest" behavior).
	seen := map[string]bool{}
	for _, item := range recent {
		if item.Value == "" || favoriteSeen[item.Value] {
			continue
		}
		key := pickerItemDedupKey(item)
		if seen[key] {
			continue
		}
		item.Group = "Recent"
		item.Favorite = m.favoriteModels[item.Value]
		item.OwnerLabel = m.modelPickerEffectiveOwner(item)
		result = append(result, item)
		seen[key] = true
	}
	for _, item := range catalog {
		if item.Value == "" || favoriteSeen[item.Value] {
			continue
		}
		key := pickerItemDedupKey(item)
		if seen[key] {
			continue
		}
		item.Favorite = m.favoriteModels[item.Value]
		result = append(result, item)
		seen[key] = true
	}
	for i := range result {
		if result[i].OwnerLabel == "" {
			continue
		}
		for index, profile := range m.modelPickerProviders() {
			if strings.EqualFold(strings.TrimSpace(profile.Name), result[i].OwnerLabel) {
				result[i].OwnerNumber = index + 1
				break
			}
		}
	}
	return result
}

// recentModelPairsForPicker returns the provider+model pairs to show under
// "Recent", newest first: the active provider/model is always pinned first
// (even before it has been recorded to history), followed by persisted
// history, de-duplicated by provider+model pair and capped to
// config.MaxRecentModels.
func (m model) recentModelPairsForPicker() []config.RecentModelEntry {
	pairs := make([]config.RecentModelEntry, 0, len(m.recentModels)+1)
	pairs = append(pairs, config.RecentModelEntry{Provider: m.providerName, Model: m.modelName})
	pairs = append(pairs, m.recentModels...)
	for index := range pairs {
		pairs[index] = m.canonicalRecentModelPair(pairs[index])
	}
	return config.NormalizeRecentModels(pairs)
}

// canonicalRecentModelPair collapses legacy OpenAI-prefixed model IDs for a
// ChatGPT profile. ChatGPT's Codex endpoint uses bare model IDs, while older
// hand-entered configuration could retain the equivalent openai/<id> spelling.
// Keep this picker-only so OpenAI-compatible gateway IDs remain untouched.
func (m model) canonicalRecentModelPair(pair config.RecentModelEntry) config.RecentModelEntry {
	pair.Provider = strings.TrimSpace(pair.Provider)
	pair.Model = strings.TrimSpace(pair.Model)
	if !m.recentPairUsesChatGPT(pair.Provider) {
		return pair
	}
	if len(pair.Model) >= len("openai/") && strings.EqualFold(pair.Model[:len("openai/")], "openai/") {
		pair.Model = strings.TrimSpace(pair.Model[len("openai/"):])
	}
	return pair
}

func (m model) recentPairUsesChatGPT(providerName string) bool {
	if profile, ok := m.savedProviderByName(providerName); ok {
		if descriptor, hasDescriptor := m.descriptorForProfile(profile); hasDescriptor {
			return providercatalog.NormalizeID(descriptor.ID) == "chatgpt"
		}
	}
	if !strings.EqualFold(strings.TrimSpace(providerName), strings.TrimSpace(m.providerName)) {
		return false
	}
	if descriptor, ok := m.activeProviderDescriptor(); ok {
		return providercatalog.NormalizeID(descriptor.ID) == "chatgpt"
	}
	return providercatalog.NormalizeID(m.providerProfile.CatalogID) == "chatgpt"
}

// modelPickerRecentItem resolves one "Recent" row for a provider+model pair,
// tagging it with OwnerProvider so choosing it can switch providers (like any
// other cross-provider picker row) even when it isn't the active provider.
func (m model) modelPickerRecentItem(registry modelregistry.Registry, providerName, modelID string) pickerItem {
	providerName = strings.TrimSpace(providerName)
	if entry, ok := registry.Resolve(modelID); ok {
		item := registryModelPickerItem(entry, "Recent")
		item.Value = modelID
		item.OwnerProvider = providerName
		return item
	}
	if profile, ok := m.savedProviderByName(providerName); ok {
		if descriptor, hasDescriptor := m.descriptorForProfile(profile); hasDescriptor {
			for _, model := range providermodelcatalog.Models(descriptor) {
				if model.ID == modelID {
					item := providerModelPickerItem(descriptor, model, "Recent")
					item.Value = modelID
					item.OwnerProvider = profile.Name
					return item
				}
			}
			item := providerModelPickerItem(descriptor, providermodelcatalog.Model{ID: modelID}, "Recent")
			item.Value = modelID
			item.OwnerProvider = profile.Name
			return item
		}
	}
	return pickerItem{Group: "Recent", Label: modelPickerDisplayName(modelID, ""), Value: modelID, OwnerProvider: providerName}
}

func registryModelPickerItem(entry modelregistry.ModelEntry, group string) pickerItem {
	item := pickerItem{
		Group: group,
		Label: firstProviderDisplayValue(entry.DisplayName, entry.ID),
		Value: entry.ID,
		// OwnerProvider defaults to the registry entry's canonical provider so
		// cross-group de-dup (pickerItemDedupKey) can distinguish the same model
		// id offered by different providers even in the plain-registry fallback
		// path (no saved providers resolved any models). Callers that resolve a
		// specific provider profile (e.g. modelPickerRecentItem) overwrite this
		// with the profile name right after calling this constructor.
		OwnerProvider: string(entry.Provider),
	}
	item.Meta = registryModelPickerMeta(entry)
	if descriptor, ok := providercatalog.Get(string(entry.Provider)); ok {
		applyProviderPickerMeta(&item, descriptor)
	}
	return item
}

func providerModelPickerItem(provider providercatalog.Descriptor, model providermodelcatalog.Model, group string) pickerItem {
	item := pickerItem{
		Group: group,
		Label: modelPickerDisplayName(model.ID, model.Description),
		Value: model.ID,
	}
	item.Meta = providerWizardModelMeta(model.ContextWindow, model.ToolCall, model.Reasoning, model.InputCost, model.OutputCost, model.Tags)
	applyProviderPickerMeta(&item, provider)
	return item
}

func discoveredModelPickerItem(provider providercatalog.Descriptor, model providermodeldiscovery.Model, group string) pickerItem {
	item := pickerItem{
		Group: group,
		Label: modelPickerDisplayName(model.ID, model.Description),
		Value: model.ID,
	}
	item.Meta = providerWizardModelMeta(model.ContextWindow, model.ToolCall, model.Reasoning, model.InputCost, model.OutputCost, model.Tags)
	applyProviderPickerMeta(&item, provider)
	return item
}

func applyProviderPickerMeta(item *pickerItem, provider providercatalog.Descriptor) {
	item.Remote = !provider.Local
	item.Local = provider.Local
	item.Provider = providerPickerTag(provider)
}

// providerPickerTag is the short, lowercase provider slug shown right-aligned on
// each model row (e.g. "anthropic", "deepseek", "ollama"). Prefers the catalog
// ID since it is already the stable lowercase identifier; falls back to a
// lowercased display name for descriptors that only carry one.
func providerPickerTag(provider providercatalog.Descriptor) string {
	if id := strings.TrimSpace(provider.ID); id != "" {
		return id
	}
	return strings.ToLower(strings.TrimSpace(provider.Name))
}

func registryModelPickerMeta(entry modelregistry.ModelEntry) string {
	parts := []string{}
	if ctx := formatContextWindow(entry.ContextLimits.ContextWindow); ctx != "" {
		parts = append(parts, ctx+" ctx")
	}
	if entry.Supports(modelregistry.ModelCapabilityToolCalling) {
		parts = append(parts, "tools")
	}
	if entry.Supports(modelregistry.ModelCapabilityReasoning) {
		parts = append(parts, "reasoning")
	}
	if entry.Supports(modelregistry.ModelCapabilityVision) {
		parts = append(parts, "vision")
	}
	return strings.Join(parts, " · ")
}

func modelPickerDisplayName(id string, description string) string {
	// The row title is the model NAME, not its marketing blurb. Catalog/discovery
	// descriptions (from models.dev) are full sentences, and several models share
	// the same one — using them as titles showed sentence-long rows that looked like
	// exact duplicates and hid the actual id (which only survived in the meta line).
	// Prefer the (prettified) id; fall back to a non-generic description only when
	// there is no id to name the row.
	id = strings.TrimSpace(id)
	if id == "" {
		if description = strings.TrimSpace(description); description != "" && !providerWizardGenericModelDescription(description) {
			return description
		}
		return "model"
	}
	name := id
	if slash := strings.LastIndex(name, "/"); slash >= 0 && slash < len(name)-1 {
		name = name[slash+1:]
	}
	name = strings.NewReplacer("-", " ", "_", " ", ":", " ").Replace(name)
	words := strings.Fields(name)
	for index, word := range words {
		words[index] = modelPickerTitleWord(word)
	}
	return strings.Join(words, " ")
}

func modelPickerTitleWord(word string) string {
	if word == "" {
		return ""
	}
	lower := strings.ToLower(word)
	switch lower {
	case "api", "gpt", "glm", "vl":
		return strings.ToUpper(lower)
	default:
		if strings.HasPrefix(lower, "gpt") || strings.HasPrefix(lower, "glm") {
			return strings.ToUpper(lower[:3]) + word[3:]
		}
		return strings.ToUpper(word[:1]) + word[1:]
	}
}

func (m model) activeProviderDescriptor() (providercatalog.Descriptor, bool) {
	if descriptor, ok := m.descriptorForProfile(m.providerProfile); ok {
		return descriptor, true
	}
	if name := strings.TrimSpace(m.providerName); name != "" {
		if descriptor, ok := providercatalog.Get(name); ok {
			return descriptor, true
		}
	}
	return providercatalog.Descriptor{}, false
}

func customProviderDescriptorForProfile(profile config.ProviderProfile) (providercatalog.Descriptor, bool) {
	if descriptor, ok := providercatalog.Get(profile.CatalogID); ok && genericProviderCatalogID(descriptor.ID) {
		return descriptor, true
	}

	baseURL := strings.TrimSpace(profile.BaseURL)
	if baseURL == "" {
		return providercatalog.Descriptor{}, false
	}
	switch profileProviderKind(profile) {
	case config.ProviderKindOpenAICompatible:
		if !sameNormalizedProviderBaseURL(baseURL, config.OpenAIBaseURL) {
			return providercatalog.Get("custom-openai-compatible")
		}
	case config.ProviderKindAnthropicCompat:
		if !sameNormalizedProviderBaseURL(baseURL, config.AnthropicBaseURL) {
			return providercatalog.Get("custom-anthropic-compatible")
		}
	case config.ProviderKindOpenAI:
		if !sameNormalizedProviderBaseURL(baseURL, config.OpenAIBaseURL) {
			return providercatalog.Get("custom-openai-compatible")
		}
	case config.ProviderKindAnthropic:
		if !sameNormalizedProviderBaseURL(baseURL, config.AnthropicBaseURL) {
			return providercatalog.Get("custom-anthropic-compatible")
		}
	}
	return providercatalog.Descriptor{}, false
}

func profileProviderKind(profile config.ProviderProfile) config.ProviderKind {
	if kind := strings.TrimSpace(string(profile.ProviderKind)); kind != "" {
		return config.ProviderKind(strings.ToLower(kind))
	}
	if provider := strings.TrimSpace(profile.Provider); provider != "" {
		return config.ProviderKind(strings.ToLower(provider))
	}
	return ""
}

func providerDescriptorByBaseURL(baseURL string) (providercatalog.Descriptor, bool) {
	normalized := normalizeProviderBaseURL(baseURL)
	if normalized == "" {
		return providercatalog.Descriptor{}, false
	}
	// Find scans the internal catalog without cloning. This runs on render-adjacent
	// paths (see modelContextWindow), where the previous All() scan cloned every
	// descriptor on every call.
	return providercatalog.Find(func(descriptor providercatalog.Descriptor) bool {
		if genericProviderCatalogID(descriptor.ID) {
			return false
		}
		// Includes legacy catalog hosts, so a profile saved against a provider's
		// earlier default base URL still maps to its catalog entry.
		return providercatalog.IsCatalogBaseURL(descriptor, normalized)
	})
}

func normalizeProviderBaseURL(baseURL string) string {
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(baseURL)), "/")
}

func sameNormalizedProviderBaseURL(left string, right string) bool {
	return normalizeProviderBaseURL(left) == normalizeProviderBaseURL(right)
}

func genericProviderCatalogID(id string) bool {
	return strings.HasPrefix(strings.TrimSpace(id), "custom-")
}

// providerEndpointKey derives an endpoint route identity for profile discovery.
// Profiles with an explicit Name use that name so distinct endpoints sharing a
// generic descriptor (e.g. custom-openai-compatible) never collide.
// Unnamed profiles qualify by base URL or descriptor ID.
func providerEndpointKey(profile config.ProviderProfile, descriptor providercatalog.Descriptor) string {
	if name := strings.TrimSpace(profile.Name); name != "" {
		return name
	}
	if baseURL := normalizeProviderBaseURL(profile.BaseURL); baseURL != "" {
		if descriptor.ID != "" {
			return descriptor.ID + "@" + baseURL
		}
		return baseURL
	}
	if descriptor.ID != "" {
		return descriptor.ID
	}
	if catID := strings.TrimSpace(profile.CatalogID); catID != "" {
		return catID
	}
	return ""
}

// activeDiscoveryKeys returns candidate lookup keys for live-discovered models
// belonging to the active provider endpoint route, in order of specificity.
// Generic descriptors (custom-*) are excluded as fallback keys so one custom
// endpoint's discovery cannot determine another endpoint's capabilities.
func (m model) activeDiscoveryKeys() []string {
	var keys []string
	seen := map[string]bool{}
	add := func(k string) {
		k = strings.TrimSpace(k)
		if k != "" && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}

	descriptor, hasDescriptor := m.activeProviderDescriptor()
	if key := providerEndpointKey(m.providerProfile, descriptor); key != "" {
		add(key)
	}
	if hasDescriptor && descriptor.ID == "chatgpt" && strings.TrimSpace(m.providerProfile.Name) != "" {
		// The canonical profile may itself be named "chatgpt". Its cache key
		// must not become a catalog-wide fallback for a different account.
		return keys
	}
	if m.providerProfile.Name != "" {
		add(m.providerProfile.Name)
	}
	if m.providerName != "" {
		add(m.providerName)
	}
	if m.providerProfile.CatalogID != "" && !genericProviderCatalogID(m.providerProfile.CatalogID) {
		add(m.providerProfile.CatalogID)
	}
	if hasDescriptor && !genericProviderCatalogID(descriptor.ID) {
		add(descriptor.ID)
	}
	if len(keys) == 0 && len(m.modelPickerLiveByProvider) == 1 {
		// When no active provider or profile is configured (e.g. dummy models in unit tests),
		// accept the single available provider entry.
		for id := range m.modelPickerLiveByProvider {
			add(id)
			break
		}
	}
	return keys
}

// discoveredModelsForActiveRoute returns the live-discovered models for the active
// endpoint route, if available in modelPickerLiveByProvider.
func (m model) discoveredModelsForActiveRoute() ([]providermodeldiscovery.Model, bool) {
	for _, key := range m.activeDiscoveryKeys() {
		if models, ok := m.modelPickerLiveByProvider[key]; ok && len(models) > 0 {
			return models, true
		}
	}
	return nil, false
}

type modelPickerModelsDiscoveredMsg struct {
	providerID  string
	endpointKey string
	models      []providermodeldiscovery.Model
	err         error
	secrets     []string
	showList    bool
	generation  int
}

// ollamaContextWindowDiscoveredMsg carries the result of an async /api/show
// probe against a local Ollama daemon (see ollamaContextWindowDiscoveryCmd).
// A zero contextWindow (or a non-nil err) means the probe found nothing
// usable and the map is left untouched, not zeroed out.
type ollamaContextWindowDiscoveredMsg struct {
	modelName     string
	contextWindow int
	err           error
}

// ollamaContextWindowDiscoveryCmd probes a local Ollama daemon's native
// /api/show endpoint for modelName's context length. Scoped to the local
// Ollama provider only (catalog ID "ollama", not "ollama-cloud" — a
// different hosted service this endpoint isn't assumed to exist on): the
// generic /v1/models discovery has no source for this metadata for
// custom/local model tags, so without this the context gauge just never
// shows for them (see modelContextWindow).
func (m model) ollamaContextWindowDiscoveryCmd(descriptor providercatalog.Descriptor, baseURL string, modelName string) tea.Cmd {
	if descriptor.ID != "ollama" {
		return nil
	}
	modelName = strings.TrimSpace(modelName)
	baseURL = strings.TrimSpace(baseURL)
	if modelName == "" || baseURL == "" {
		return nil
	}
	discover := m.discoverOllamaContextWindow
	if discover == nil {
		discover = func(ctx context.Context, baseURL string, model string) (int, error) {
			return providermodeldiscovery.DiscoverOllamaContextWindow(ctx, baseURL, model, providermodeldiscovery.Options{})
		}
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, 8*time.Second)
		defer cancel()
		window, err := discover(ctx, baseURL, modelName)
		return ollamaContextWindowDiscoveredMsg{modelName: modelName, contextWindow: window, err: err}
	}
}

func (m model) normalizeProfileForProvider(provider providercatalog.Descriptor) config.ProviderProfile {
	profile := m.providerProfile
	normalizeIdentity := profileMatchesProviderBaseURL(profile, provider) ||
		genericProviderCatalogID(profile.Name) ||
		genericProviderCatalogID(profile.CatalogID) ||
		strings.TrimSpace(profile.Name) == "" ||
		strings.TrimSpace(profile.CatalogID) == ""
	if normalizeIdentity {
		// Only canonicalize an empty or generic placeholder name — never clobber a
		// real user-provided profile name. The credential store is keyed by
		// profile.Name (SecureProviderProfile stores under Name), so rewriting it
		// here made the later profileWithCredential lookup miss the saved key and
		// rebuild a keyless provider — a 401 on every /model switch for any profile
		// named differently from its catalog id (e.g. "my-openai").
		if strings.TrimSpace(profile.Name) == "" || genericProviderCatalogID(profile.Name) {
			profile.Name = provider.ID
		}
		profile.CatalogID = provider.ID
	}
	if strings.TrimSpace(profile.BaseURL) == "" {
		profile.BaseURL = provider.DefaultBaseURL
	}
	if strings.TrimSpace(string(profile.ProviderKind)) == "" {
		profile.ProviderKind = providerWizardProviderKind(provider)
	}
	if strings.TrimSpace(profile.APIFormat) == "" {
		profile.APIFormat = providerWizardAPIFormat(provider)
	}
	if len(provider.AuthEnvVars) > 0 && (strings.TrimSpace(profile.APIKeyEnv) == "" || normalizeIdentity) {
		profile.APIKeyEnv = provider.AuthEnvVars[0]
	}
	if strings.TrimSpace(profile.APIKey) == "" && strings.TrimSpace(profile.APIKeyEnv) != "" {
		profile.APIKey = strings.TrimSpace(os.Getenv(profile.APIKeyEnv))
	}
	return profile
}

func profileMatchesProviderBaseURL(profile config.ProviderProfile, provider providercatalog.Descriptor) bool {
	return providercatalog.IsCatalogBaseURL(provider, profile.BaseURL)
}

func (m model) applyModelPickerModelsDiscovered(msg modelPickerModelsDiscoveredMsg) model {
	m.modelPickerLoading = false
	m.modelPickerLoadingProviderID = ""
	key := modelPickerDiscoveryKey(msg.endpointKey, msg.providerID)
	errorsByProvider := make(map[string]string, len(m.modelPickerErrorsByProvider)+1)
	for k, v := range m.modelPickerErrorsByProvider {
		errorsByProvider[k] = v
	}
	delete(errorsByProvider, key)
	if msg.err != nil {
		message := providermodeldiscovery.RedactError(msg.err, msg.secrets...).Error()
		errorsByProvider[key] = truncateTUIOutput(sanitizeCardField(message), 240)
	} else if len(msg.models) == 0 {
		errorsByProvider[key] = "models endpoint returned no visible coding models"
	}
	m.modelPickerErrorsByProvider = errorsByProvider
	if msg.err != nil || len(msg.models) == 0 {
		return m
	}
	newMap := make(map[string][]providermodeldiscovery.Model, len(m.modelPickerLiveByProvider)+2)
	for k, v := range m.modelPickerLiveByProvider {
		newMap[k] = v
	}
	modelsCopy := append([]providermodeldiscovery.Model{}, msg.models...)
	if msg.endpointKey != "" {
		newMap[msg.endpointKey] = modelsCopy
	}
	// Subscription catalogs belong to the account/profile, so a second ChatGPT
	// login must not overwrite another profile's entitlements under a shared ID.
	if msg.providerID != "" && ((!genericProviderCatalogID(msg.providerID) && msg.providerID != "chatgpt") || msg.endpointKey == "") {
		newMap[msg.providerID] = modelsCopy
	}
	m.modelPickerLiveByProvider = newMap
	// Rebuild the open picker so this provider's section shows its live models,
	// preserving the current query + selection.
	if m.picker != nil && m.picker.kind == pickerModel {
		selectedValue := ""
		query := m.picker.query
		if item, ok := m.picker.current(); ok {
			selectedValue = item.Value
		}
		m.picker = m.newModelPicker()
		if m.picker != nil {
			m.picker.query = query
			m.picker.applyQuery()
			m.selectPickerValue(selectedValue)
		}
	}
	return m
}

func (m model) toggleModelFavorite() model {
	if m.picker == nil || m.picker.kind != pickerModel {
		return m
	}
	item, ok := m.picker.current()
	if !ok || strings.TrimSpace(item.Value) == "" {
		return m
	}
	if m.favoriteModels == nil {
		m.favoriteModels = map[string]bool{}
	}
	if m.favoriteModels[item.Value] {
		delete(m.favoriteModels, item.Value)
	} else {
		m.favoriteModels[item.Value] = true
	}
	if err := m.persistFavoriteModels(); err != nil {
		m.transcript = reduceTranscript(m.transcript, transcriptAction{kind: actionAppendError, text: "favorite save error: " + err.Error()})
	}
	selectedValue := item.Value
	query := m.picker.query
	m.picker = m.newModelPicker()
	m.picker.query = query
	m.picker.applyQuery()
	m.selectPickerValue(selectedValue)
	return m
}

func (m model) persistFavoriteModels() error {
	if strings.TrimSpace(m.userConfigPath) == "" {
		return nil
	}
	_, err := config.SetFavoriteModels(m.userConfigPath, favoriteModelValues(m.favoriteModels))
	return err
}

// recordRecentModels prepends the given provider+model pairs (in order, so the
// last pair ends up frontmost) to the in-memory recent-selection history,
// de-duplicates by provider+model pair (moving a re-selected pair back to the
// front rather than leaving a stale older copy), caps the result, and persists
// it in a single normalize+write regardless of how many pairs are given. Model
// switches record both the outgoing and incoming pair for one logical switch —
// otherwise the model a session started on would silently drop out of "Recent"
// the moment you switch away from it once — and batching avoids two
// synchronous read-modify-write disk operations for a single user action.
// Persistence is skipped when there is no user config path, but the in-memory
// history is still updated so the picker reflects the selection for the rest
// of the session. Returns the receiver unchanged (no re-normalization, no
// write) when every pair has a blank model id.
func (m model) recordRecentModels(pairs ...config.RecentModelEntry) model {
	m, changed := m.updateRecentModels(pairs...)
	if !changed {
		return m
	}
	if path := strings.TrimSpace(m.userConfigPath); path != "" {
		if _, err := config.SetRecentModels(path, m.recentModels); err != nil {
			m.transcript = reduceTranscript(m.transcript, transcriptAction{kind: actionAppendError, text: "recent model save error: " + err.Error()})
		}
	}
	return m
}

// updateRecentModels performs recordRecentModels' in-memory half. A model
// switch whose selection transaction failed still belongs in this session's
// picker history, but must not make another blocking persistence attempt while
// the same config lock is unavailable.
func (m model) updateRecentModels(pairs ...config.RecentModelEntry) (model, bool) {
	entries := append([]config.RecentModelEntry{}, m.recentModels...)
	changed := false
	for _, pair := range pairs {
		modelID := strings.TrimSpace(pair.Model)
		if modelID == "" {
			continue
		}
		changed = true
		entries = append([]config.RecentModelEntry{{Provider: strings.TrimSpace(pair.Provider), Model: modelID}}, entries...)
	}
	if !changed {
		return m, false
	}
	m.recentModels = normalizeRecentModelEntries(entries)
	return m, true
}

// normalizeRecentModelEntries trims, drops entries with no model id,
// de-duplicates by provider+model pair (keeping the first/newest occurrence),
// and caps the result to config.MaxRecentModels. Delegates to
// config.NormalizeRecentModels so options loaded outside of config.Resolve
// (e.g. tests constructing Options directly) can never drift from the
// persisted-config normalization rules.
func normalizeRecentModelEntries(entries []config.RecentModelEntry) []config.RecentModelEntry {
	return config.NormalizeRecentModels(entries)
}

func favoriteModelSet(models []string) map[string]bool {
	if len(models) == 0 {
		return nil
	}
	favorites := map[string]bool{}
	for _, model := range models {
		model = strings.TrimSpace(model)
		if model == "" {
			continue
		}
		favorites[model] = true
	}
	if len(favorites) == 0 {
		return nil
	}
	return favorites
}

func favoriteModelValues(favorites map[string]bool) []string {
	values := make([]string, 0, len(favorites))
	for model, favorite := range favorites {
		model = strings.TrimSpace(model)
		if !favorite || model == "" {
			continue
		}
		values = append(values, model)
	}
	sort.Strings(values)
	return values
}

func (m *model) selectPickerValue(value string) {
	if m.picker == nil || value == "" {
		return
	}
	for index, item := range m.picker.items {
		if item.Value == value {
			m.picker.selected = index
			return
		}
	}
}

// newEffortPicker lists the reasoning efforts the active model supports plus an
// "auto" option, preselecting the current preference. When the model exposes no
// effort controls, still returns a single "auto" picker so the user gets the
// popup affordance on /effort instead of a static status card. When the levels are
// not known, one can still be typed (see handleEffortCommand).
func (m model) newEffortPicker() *commandPicker {
	efforts := m.availableReasoningEfforts()
	items := []pickerItem{{Label: "auto", Value: "auto"}}
	selected := 0
	if m.reasoningEffort == "" {
		selected = 0
	}
	for _, effort := range efforts {
		items = append(items, pickerItem{Label: string(effort), Value: string(effort)})
		if m.reasoningEffort != "" && effort == m.reasoningEffort {
			selected = len(items) - 1
		}
	}
	return &commandPicker{kind: pickerEffort, title: "select reasoning effort", items: items, selected: selected}
}

// newThemePicker lists the terminal-native system theme followed by named palettes
// in one flat list. Old dark/light preferences migrate to System rather than
// appearing as choices: they would imply a terminal-canvas change that Zero
// deliberately does not make.
func (m model) newThemePicker() *commandPicker {
	items := make([]pickerItem, 0, len(themeModes))
	selected := 0
	for _, name := range themeModes {
		item := pickerItem{Label: name, Value: name}
		if name == string(themeSystem) {
			item.Label = "System"
		} else if entry, ok := lookupTheme(name); ok {
			item.Label = entry.Label
		}
		items = append(items, item)
		if name == string(m.themeMode) {
			selected = len(items) - 1
		}
	}
	// allItems lets the query filter restore rows on Backspace (one-way narrowing
	// otherwise, since applyQuery falls back to the current items without it).
	return &commandPicker{kind: pickerTheme, title: "Choose a theme", items: items, allItems: append([]pickerItem{}, items...), selected: selected}
}

// newNotifyPicker lists the FULL (mode, focus) space from notifyPickerChoices
// (every valid pair has a row, so a setting like (off, always) is always
// preselectable and Enter can never silently commit a different pair). Each
// row's Value is the same synthetic string the text /notify handler accepts
// ("<mode> <focus>"), so /notify with no arg and the picker share one commit
// path through handleNotifyCommand. Preselection uses the LIVE session pair
// (m.notifyMode/m.notifyFocusMode, initialized from the resolved config) — not
// the stored file, which can disagree when a project config overrides notify
// for this session. Blank live fields resolve to their effective defaults for
// preselection only; committing a row is an explicit choice and persists that
// pair. There is no live preview — notify affects the next notification, not
// the current view.
func (m model) newNotifyPicker() *commandPicker {
	choices := notifyPickerChoices()
	items := make([]pickerItem, 0, len(choices))
	selected := 0
	activeMode := m.notifyMode
	if strings.TrimSpace(activeMode) == "" {
		activeMode = string(notify.ModeBoth)
	}
	activeFocus := m.notifyFocusMode
	if strings.TrimSpace(activeFocus) == "" {
		activeFocus = string(notify.FocusUnfocused)
	}
	for _, c := range choices {
		items = append(items, pickerItem{
			Group: "When Zero needs your input",
			Label: c.label,
			Value: c.mode + " " + c.focusMode,
			Meta:  c.subtitle(),
		})
		if c.mode == activeMode && c.focusMode == activeFocus {
			selected = len(items) - 1
		}
	}
	return &commandPicker{kind: pickerNotify, title: "select notify mode", items: items, allItems: append([]pickerItem{}, items...), selected: selected}
}

// pickerMoved advances the open picker's cursor by delta. Theme candidates render
// only in the picker preview; their active palette is applied only after Enter.
// Safe to call with no picker open. Callers mutate through m.picker (a pointer),
// so the value receiver is fine.
func (m model) pickerMoved(delta int) (model, tea.Cmd) {
	if m.picker == nil {
		return m, nil
	}
	m.picker.move(delta)
	if m.picker.kind == pickerPet {
		return m.schedulePetPreview()
	}
	return m, nil
}
