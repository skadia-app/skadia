package agent

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/agent/llmwire"
)

// Tool exposure modes. The mode is chosen per turn from the context budget:
// full offers every visible tool, index offers a tool directory plus
// load_tools, domains offers an area directory plus load_tools.
const (
	ExposureAuto    = "auto"
	ExposureFull    = "full"
	ExposureIndex   = "index"
	ExposureDomains = "domains"
)

// Meta tools live in the agent loop, not in the registry: they need per-turn
// state, are not audited, and are not part of the capability manifest.
const (
	MetaToolLoadTools          = "load_tools"
	MetaToolAnswerWithoutTools = "answer_without_tools"
)

// Sources of a loaded tool, reported in chat.tools_loaded.
const (
	ToolSourceCore         = "core"
	ToolSourceCoreFill     = "core_fill"
	ToolSourcePreviousTurn = "previous_turn"
	ToolSourceFollowUp     = "follow_up"
	ToolSourceEntity       = "entity"
	ToolSourceLoadTools    = "load_tools"
)

// First-step policies for index and domains mode. Full mode never forces a
// first step.
const (
	// FirstStepNone leaves the first step to the model.
	FirstStepNone = "none"
	// FirstStepTool requires a tool call in the first step; the model picks
	// from the whole offer, including answer_without_tools.
	FirstStepTool = "tool"
	// FirstStepRoute makes choosing tools a step of its own: the first step
	// offers load_tools and answer_without_tools (plus the tools carried over
	// from the previous answer), the step after it requires a call from the
	// offer.
	FirstStepRoute = "route"
)

// defaultFirstStep is the policy used when none is configured. Choosing
// tools in a step of its own lets models with a small context window, which
// see only a directory, name the tools they need before they act; full mode
// is not affected.
const defaultFirstStep = FirstStepRoute

func normalizeFirstStep(policy string) string {
	switch policy {
	case FirstStepNone, FirstStepTool, FirstStepRoute:
		return policy
	default:
		return defaultFirstStep
	}
}

const (
	// exposureMinPreloadTokens is P_min: room for the basic kit and a few
	// preselected definitions in index and domains mode.
	exposureMinPreloadTokens = 500
	// exposureReserveFraction and exposureReserveMinTokens define V, the
	// reserve for history, the question, and tool results.
	exposureReserveFraction  = 0.20
	exposureReserveMinTokens = 1000
	// maxLoadToolsCallsPerTurn bounds load_tools calls in one turn.
	maxLoadToolsCallsPerTurn = 3
	// maxMetaStepsPerTurn bounds steps with only meta tool calls; such steps
	// do not count as a step of the turn.
	maxMetaStepsPerTurn = maxLoadToolsCallsPerTurn + 1
)

func isMetaTool(name string) bool {
	return name == MetaToolLoadTools || name == MetaToolAnswerWithoutTools
}

// handleMetaCall runs load_tools or answer_without_tools and returns the tool
// result. isMeta is false for registry tools.
func (s *exposureState) handleMetaCall(call pendingToolCall) (content string, isMeta bool, isError bool) {
	switch call.Name {
	case MetaToolLoadTools:
		result := s.loadTools(call.Args)
		return marshalResult(result), true, result.Error != ""
	case MetaToolAnswerWithoutTools:
		s.answerWithoutTools = true
		return `{"status":"ok"}`, true, false
	default:
		return "", false, false
	}
}

// notLoadedMessage explains why a tool call outside the offer was refused.
func (s *exposureState) notLoadedMessage(name string) string {
	if _, ok := s.catalog.lookup(name); ok {
		return fmt.Sprintf("Error: tool %q is not loaded. Load it with load_tools first.", name)
	}
	reason := s.catalog.Unavailable[name]
	if reason == "" {
		reason = ToolUnavailableUnknown
	}
	return fmt.Sprintf("Error: tool %q is not available (%s).", name, reason)
}

// areaSkills maps capability areas to the skills that describe them. Areas
// without a skill (automation_tags, capabilities, other) load only tools.
var areaSkills = map[string][]string{
	"activities":       {"activities"},
	"routing":          {"routing"},
	"segments":         {"segments"},
	"gear":             {"gear"},
	"documents_photos": {"photos"},
	"health_training":  {"health", "training"},
	"geo":              {"geo"},
}

// AreaSkills returns a copy of the area-to-skill mapping.
func AreaSkills() map[string][]string {
	out := make(map[string][]string, len(areaSkills))
	for area, skills := range areaSkills {
		out[area] = slices.Clone(skills)
	}
	return out
}

// ContextWindowTooSmallError reports that no exposure mode fits the window.
type ContextWindowTooSmallError struct {
	Required   int
	Configured int
}

func (e *ContextWindowTooSmallError) Error() string {
	return fmt.Sprintf("context window too small: %d tokens required, %d configured", e.Required, e.Configured)
}

// exposureState holds the tool offer of one turn.
type exposureState struct {
	mode      string
	requested string
	reason    string

	catalog ToolCatalog
	skills  map[string]*Skill
	profile *ModelProfile
	window  int
	// basePrompt is the mode-independent rules part of the system prompt.
	basePrompt string
	// turn opens the variable part of the system prompt.
	turn TurnContext
	// forceFirstTool requires a tool call in the first step (index/domains).
	forceFirstTool bool
	// routeFirst makes the first step a choice of tools (index/domains): it
	// offers only the meta tools and the carried-over tools. Implies
	// forceFirstTool.
	routeFirst bool
	// choosing is set while the calls of a tool-choice step run: only the
	// tools of that step's offer and the tools its load_tools calls loaded
	// are executable.
	choosing bool

	loaded    []string
	source    map[string]string
	lastUsed  map[string]int
	clock     int
	protected map[string]bool
	evicted   []string
	// preloadSkills are skill texts in the system prompt (index/domains).
	preloadSkills []*Skill
	// pre is the preselection of this turn, reused when full mode switches
	// to index mode.
	pre preselection

	loadCalls          int
	answerWithoutTools bool
	// skillTokens are the estimated tokens of skill texts returned by
	// load_tools in this turn; they stay in the request like P.
	skillTokens int
}

func exposureReserveTokens(window int) int {
	reserve := max(int(float64(window)*exposureReserveFraction), exposureReserveMinTokens)
	return reserve
}

func normalizeExposureMode(mode string) string {
	switch mode {
	case ExposureFull, ExposureIndex, ExposureDomains:
		return mode
	default:
		return ExposureAuto
	}
}

// SelectExposure chooses the exposure mode for a turn from the budget
// equation F(mode) + P + R + V <= W.
func selectExposure(catalog ToolCatalog, skills map[string]*Skill, profile *ModelProfile, window int, basePrompt string, turn TurnContext, firstStep string) (*exposureState, error) {
	firstStep = normalizeFirstStep(firstStep)
	state := &exposureState{
		catalog:    catalog,
		skills:     skills,
		profile:    profile,
		window:     window,
		basePrompt: basePrompt,
		turn:       turn,
		source:     map[string]string{},
		lastUsed:   map[string]int{},
		protected:  map[string]bool{},
	}
	requested := ExposureAuto
	if profile != nil {
		requested = normalizeExposureMode(profile.ToolExposure)
	}
	state.requested = requested
	if window <= 0 {
		state.mode = ExposureFull
		if requested != ExposureAuto {
			state.mode = requested
		}
		state.reason = "no_context_window"
		state.initKit(firstStep)
		return state, nil
	}
	if requested != ExposureAuto {
		if policy, ok := state.fittingFirstStep(requested, firstStep); ok {
			state.mode = requested
			state.reason = "profile_setting"
			state.initKit(policy)
			return state, nil
		}
		state.reason = "profile_setting_does_not_fit"
	}
	for _, mode := range []string{ExposureFull, ExposureIndex, ExposureDomains} {
		if policy, ok := state.fittingFirstStep(mode, firstStep); ok {
			state.mode = mode
			if state.reason == "" {
				state.reason = "budget"
			}
			state.initKit(policy)
			return state, nil
		}
	}
	return nil, &ContextWindowTooSmallError{Required: state.requiredTokens(ExposureDomains, fallbackFirstStep(firstStep)), Configured: window}
}

// fittingFirstStep returns the first-step policy a mode fits with: the
// requested one, or for the tool-choice step, whose instruction takes room
// in the fixed prompt, the plain required first call. A window too small
// for the choice step thus keeps the mode it had without it.
func (s *exposureState) fittingFirstStep(mode, firstStep string) (string, bool) {
	if s.modeFits(mode, firstStep) {
		return firstStep, true
	}
	if fallback := fallbackFirstStep(firstStep); fallback != firstStep && s.modeFits(mode, fallback) {
		return fallback, true
	}
	return "", false
}

// fallbackFirstStep is the policy tried when a mode does not fit with the
// requested one.
func fallbackFirstStep(firstStep string) string {
	if firstStep == FirstStepRoute {
		return FirstStepTool
	}
	return firstStep
}

func (s *exposureState) responseTokens() int {
	return responseTokenBudget(s.profile, s.window)
}

func (s *exposureState) requiredTokens(mode string, firstStep string) int {
	probe := *s
	probe.mode = mode
	probe.loaded = nil
	if mode == ExposureFull {
		for _, info := range s.catalog.Visible {
			probe.loaded = append(probe.loaded, info.Name)
		}
	}
	probe.preloadSkills = nil
	probe.setFirstStep(firstStep)
	fixed := estimatedRequestTokens([]conversationMessage{probe.systemMessage()}, probe.activeDefs(), 0)
	required := fixed + s.responseTokens() + exposureReserveTokens(s.window)
	if mode != ExposureFull {
		required += exposureMinPreloadTokens
	}
	return required
}

func (s *exposureState) modeFits(mode string, firstStep string) bool {
	return s.requiredTokens(mode, firstStep) <= s.window
}

// currentTokens is F + P for the current offer (system prompt and tools).
func (s *exposureState) currentTokens() int {
	return estimatedRequestTokens([]conversationMessage{s.systemMessage()}, s.activeDefs(), 0) + s.skillTokens
}

func (s *exposureState) fits() bool {
	if s.window <= 0 {
		return true
	}
	return s.currentTokens()+s.responseTokens()+exposureReserveTokens(s.window) <= s.window
}

func (s *exposureState) maxLoaded() int {
	if s.profile != nil && s.profile.MaxTools > 0 {
		return s.profile.MaxTools
	}
	return 6
}

// groupLimit is the tool count allowed while loading names: max_tools, but
// at least the basic kit plus the group, so a tool whose Requires alone
// exceed max_tools can still be loaded when the token budget allows it.
func (s *exposureState) groupLimit(names []string) int {
	needed := slices.Clone(names)
	for _, name := range s.loaded {
		if s.source[name] == ToolSourceCore && !slices.Contains(needed, name) {
			needed = append(needed, name)
		}
	}
	return max(s.maxLoaded(), len(needed))
}

// initKit loads the basic kit: resolve_entity in every mode; in full mode
// every visible tool.
func (s *exposureState) initKit(firstStep string) {
	s.setFirstStep(firstStep)
	if s.mode == ExposureFull {
		for _, info := range s.catalog.Visible {
			s.add(info.Name, ToolSourceCore)
		}
		return
	}
	if _, ok := s.catalog.lookup("resolve_entity"); ok {
		s.add("resolve_entity", ToolSourceCore)
		s.protected["resolve_entity"] = true
	}
}

// setFirstStep applies a first-step policy to the current mode.
func (s *exposureState) setFirstStep(policy string) {
	s.forceFirstTool = policy != FirstStepNone && s.mode != ExposureFull
	s.routeFirst = policy == FirstStepRoute && s.mode != ExposureFull
}

func (s *exposureState) firstStep() string {
	switch {
	case s.routeFirst:
		return FirstStepRoute
	case s.forceFirstTool:
		return FirstStepTool
	default:
		return FirstStepNone
	}
}

func (s *exposureState) add(name, source string) {
	if slices.Contains(s.loaded, name) {
		return
	}
	s.loaded = append(s.loaded, name)
	s.source[name] = source
	s.clock++
	s.lastUsed[name] = s.clock
}

func (s *exposureState) remove(name string) {
	s.loaded = slices.DeleteFunc(s.loaded, func(v string) bool { return v == name })
	delete(s.source, name)
	delete(s.lastUsed, name)
}

// group returns name plus its visible Requires, or nil when name is not visible.
func (s *exposureState) group(name string) []string {
	info, ok := s.catalog.lookup(name)
	if !ok {
		return nil
	}
	out := []string{name}
	for _, dep := range info.Requires {
		if _, ok := s.catalog.lookup(dep); ok {
			out = append(out, dep)
		}
	}
	return out
}

func (s *exposureState) newNames(names []string) []string {
	out := []string{}
	for _, name := range names {
		if !slices.Contains(s.loaded, name) && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// tryAddGroup adds a tool group if it fits the budget and max_tools without
// evicting anything.
func (s *exposureState) tryAddGroup(names []string, source string) bool {
	fresh := s.newNames(names)
	if len(fresh) == 0 {
		return true
	}
	if len(s.loaded)+len(fresh) > s.maxLoaded() {
		return false
	}
	for _, name := range fresh {
		s.add(name, source)
	}
	if s.fits() {
		return true
	}
	for _, name := range fresh {
		s.remove(name)
	}
	return false
}

func (s *exposureState) tryAddSkill(skill *Skill) bool {
	if skill == nil || slices.Contains(s.preloadSkills, skill) {
		return true
	}
	s.preloadSkills = append(s.preloadSkills, skill)
	if s.fits() {
		return true
	}
	s.preloadSkills = s.preloadSkills[:len(s.preloadSkills)-1]
	return false
}

// preselection carries the candidates for index and domains mode.
type preselection struct {
	PreviousTurn []string
	CoreFill     []string
}

// preselect loads candidates in order until the budget or max_tools is
// reached. Write tools come only from the previous turn: the ones it called
// and the follow-up write tools of the areas it touched.
func (s *exposureState) preselect(p preselection) {
	s.pre = p
	if s.mode == ExposureFull {
		return
	}
	for _, name := range p.PreviousTurn {
		s.tryAddGroup(s.group(name), ToolSourcePreviousTurn)
	}
	for _, name := range s.followUpWrites(p) {
		s.tryAddGroup(s.group(name), ToolSourceFollowUp)
	}
	// Skill texts of the preselected areas come after the tools: a tool
	// definition is worth more than guidance for it.
	for _, skill := range s.skillsForPreselection(p) {
		s.tryAddSkill(skill)
	}
	for _, name := range p.CoreFill {
		if len(s.loaded) >= s.maxLoaded() {
			break
		}
		if info, ok := s.catalog.lookup(name); ok && !info.Write {
			s.tryAddGroup(s.group(name), ToolSourceCoreFill)
		}
	}
}

// followUpWrites returns the enabled follow-up write tools for the areas of
// the previous turn's tools, in the order of those tools.
func (s *exposureState) followUpWrites(p preselection) []string {
	out := []string{}
	areas := []string{}
	for _, tool := range p.PreviousTurn {
		info, ok := s.catalog.lookup(tool)
		if !ok || slices.Contains(areas, info.Area) {
			continue
		}
		areas = append(areas, info.Area)
		for _, name := range followUpWriteTools[info.Area] {
			if write, ok := s.catalog.lookup(name); ok && write.Write && !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}

// skillsForPreselection returns skills for the areas of previous-turn tools,
// in a stable order.
func (s *exposureState) skillsForPreselection(p preselection) []*Skill {
	names := []string{}
	for _, tool := range p.PreviousTurn {
		if info, ok := s.catalog.lookup(tool); ok {
			names = append(names, areaSkills[info.Area]...)
		}
	}
	out := []*Skill{}
	for _, name := range names {
		if skill := s.skills[name]; skill != nil && !slices.Contains(out, skill) {
			out = append(out, skill)
		}
	}
	return out
}

// markCalled protects a tool called in this turn from eviction.
func (s *exposureState) markCalled(name string) {
	if !slices.Contains(s.loaded, name) {
		return
	}
	s.protected[name] = true
	s.clock++
	s.lastUsed[name] = s.clock
}

// evictOne removes an unprotected tool: first the core fill, last loaded
// first, because it is only a guess ordered by importance; then the least
// recently used tool.
func (s *exposureState) evictOne() (string, bool) {
	if name, ok := s.evictCoreFill(); ok {
		return name, true
	}
	if s.mode == ExposureFull {
		return "", false
	}
	victim := ""
	for _, name := range s.loaded {
		if s.protected[name] {
			continue
		}
		if victim == "" || s.lastUsed[name] < s.lastUsed[victim] {
			victim = name
		}
	}
	if victim == "" {
		return "", false
	}
	s.evict(victim)
	return victim, true
}

// evictCoreFill removes the last loaded unprotected core-fill tool.
func (s *exposureState) evictCoreFill() (string, bool) {
	if s.mode == ExposureFull {
		return "", false
	}
	for _, name := range slices.Backward(s.loaded) {
		if !s.protected[name] && s.source[name] == ToolSourceCoreFill {
			s.evict(name)
			return name, true
		}
	}
	return "", false
}

func (s *exposureState) evict(name string) {
	s.remove(name)
	s.evicted = append(s.evicted, name)
}

// activeDefs returns the tool definitions offered to the model in order:
// meta tools, then loaded tools in load order, i.e. basic kit, preselection,
// load_tools (full mode: all visible tools by name). The order only changes
// when a tool is loaded or evicted, so it is stable between steps otherwise.
func (s *exposureState) activeDefs() []llmwire.ToolDefinition {
	if s.answerWithoutTools {
		return nil
	}
	return s.offeredDefs()
}

// historyDefs returns the definitions of the offer even after
// answer_without_tools, for backends that need tool definitions to accept a
// history with tool calls.
func (s *exposureState) historyDefs() []llmwire.ToolDefinition {
	return s.offeredDefs()
}

// choiceDefs is the offer of the tool-choice step: the meta tools and the
// tools carried over from the previous answer (its tools and the follow-up
// write tools of its areas), so a follow-up can act on them directly. The
// general read tools are left out, so the model names what it needs.
func (s *exposureState) choiceDefs() []llmwire.ToolDefinition {
	defs := []llmwire.ToolDefinition{s.loadToolsDefinition(), answerWithoutToolsDefinition()}
	for _, name := range s.loaded {
		switch s.source[name] {
		case ToolSourcePreviousTurn, ToolSourceFollowUp:
			if info, ok := s.catalog.lookup(name); ok {
				defs = append(defs, info.Definition)
			}
		}
	}
	return defs
}

// offeredDefs keeps load_tools in the list after its call limit is reached, so
// the tool list stays stable within a turn; further calls get an error result.
func (s *exposureState) offeredDefs() []llmwire.ToolDefinition {
	defs := []llmwire.ToolDefinition{}
	if s.mode != ExposureFull {
		defs = append(defs, s.loadToolsDefinition())
		if s.forceFirstTool {
			defs = append(defs, answerWithoutToolsDefinition())
		}
	}
	names := slices.Clone(s.loaded)
	if s.mode == ExposureFull {
		sort.Strings(names)
	}
	for _, name := range names {
		if info, ok := s.catalog.lookup(name); ok {
			defs = append(defs, info.Definition)
		}
	}
	return defs
}

// allowedNames lists registry tools the model may call in this turn.
func (s *exposureState) allowedNames() []string {
	if s.choosing {
		// The choice step's offer plus what its load_tools calls loaded;
		// core-fill tools, loaded but not offered there, are not callable.
		names := toolDefinitionNames(s.choiceDefs())
		for _, name := range s.loaded {
			if s.source[name] == ToolSourceLoadTools && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
		return names
	}
	return slices.Clone(s.loaded)
}

// replayAllowed reports whether the result of a call may be stored and
// replayed: the tool is visible to the user now, is not marked NoReplay, and
// the call itself would be allowed now.
func (s *exposureState) replayAllowed(name string, args json.RawMessage) bool {
	if s == nil {
		return false
	}
	info, ok := s.catalog.lookup(name)
	return ok && !info.NoReplay && (info.ReplayCall == nil || info.ReplayCall(args))
}

func (s *exposureState) loadToolsDefinition() llmwire.ToolDefinition {
	areas := []string{}
	for _, area := range s.catalog.Areas {
		if s.areaHasVisibleTools(area.Name) {
			areas = append(areas, area.Name)
		}
	}
	// An empty enum is rejected by strict schema validators.
	areaItems := map[string]any{"type": "string"}
	if len(areas) > 0 {
		areaItems["enum"] = areas
	}
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"names": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Tool names from the tool directory."},
			"areas": map[string]any{"type": "array", "items": areaItems, "description": "Load the tools of whole areas."},
		},
		"additionalProperties": false,
	}
	raw, _ := json.Marshal(schema)
	return llmwire.ToolDefinition{
		Name:        MetaToolLoadTools,
		Description: "Load tools from the tool directory so they can be called. Pass tool names and/or areas. Loading does not count as a step.",
		InputSchema: raw,
	}
}

func answerWithoutToolsDefinition() llmwire.ToolDefinition {
	return llmwire.ToolDefinition{
		Name:        MetaToolAnswerWithoutTools,
		Description: "Only for greetings, thanks or questions that need none of the user's data. Afterwards answer directly.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
	}
}

func (s *exposureState) areaHasVisibleTools(area string) bool {
	for _, info := range s.catalog.Visible {
		if info.Area == area {
			return true
		}
	}
	return false
}

func (s *exposureState) areaTools(area string) []ToolInfo {
	out := []ToolInfo{}
	for _, info := range s.catalog.Visible {
		if info.Area == area && !info.Write {
			out = append(out, info)
		}
	}
	for _, info := range s.catalog.Visible {
		if info.Area == area && info.Write {
			out = append(out, info)
		}
	}
	return out
}

// --- system prompt ------------------------------------------------------------

// A request is built in this order, so that its stable prefix can be cached:
// tool definitions (offeredDefs), the fixed part of the system prompt, the
// variable part, then the conversation. In full mode the tool definitions and
// the fixed part are byte-identical over the steps of a turn and over turns
// with the same visible tools; in index and domains mode they stay the same
// between the steps of a turn until load_tools or eviction changes the offer.

// systemMessage returns the system message: the fixed part as Content and
// the variable part as SystemSuffix.
func (s *exposureState) systemMessage() conversationMessage {
	return conversationMessage{Role: "system", Content: s.fixedPrompt(), SystemSuffix: s.variablePrompt()}
}

// systemPrompt returns the whole system prompt as the model sees it.
func (s *exposureState) systemPrompt() string {
	return joinSystemPrompt(s.fixedPrompt(), s.variablePrompt())
}

// fixedPrompt is the part of the system prompt that depends only on the mode,
// the visible tools and the profile: rules, directory, the hints about
// what the user's settings close, and in full mode all skills with their examples.
func (s *exposureState) fixedPrompt() string {
	sections := []string{s.basePrompt}
	switch s.mode {
	case ExposureIndex:
		sections = append(sections, s.toolDirectory())
	case ExposureDomains:
		sections = append(sections, s.areaDirectory())
	}
	for _, hint := range []string{s.disabledWritesHint(), s.closedAreasHint()} {
		if hint != "" {
			sections = append(sections, hint)
		}
	}
	if s.mode == ExposureFull {
		sections = append(sections, s.skillSections(s.allSkills())...)
	}
	return strings.Join(sections, "\n\n")
}

// variablePrompt is the part of the system prompt that changes per turn: the
// turn context, and in index and domains mode the preselected skills with
// their examples.
func (s *exposureState) variablePrompt() string {
	sections := []string{}
	if turn := s.turn.Prompt(); turn != "" {
		sections = append(sections, turn)
	}
	if s.mode != ExposureFull {
		sections = append(sections, s.skillSections(s.preloadSkills)...)
	}
	return strings.Join(sections, "\n\n")
}

// joinSystemPrompt joins the fixed and the variable part of a system prompt.
// Backends without explicit cache breakpoints get one text whose prefix is
// the fixed part.
func joinSystemPrompt(fixed, variable string) string {
	if variable == "" {
		return fixed
	}
	if fixed == "" {
		return variable
	}
	return fixed + "\n\n" + variable
}

// skillSections renders skill texts followed by the profile's examples from
// those skills.
func (s *exposureState) skillSections(skills []*Skill) []string {
	sections := make([]string, 0, len(skills)+1)
	for _, skill := range skills {
		sections = append(sections, skill.ToContextString())
	}
	if s.profile != nil && s.profile.FewShotCount > 0 {
		exampleSkills := skills
		if s.profile.SystemPromptMode == "compact" {
			exampleSkills = skillsWithoutRoutingExamples(exampleSkills)
		}
		if examples := collectFewShots(exampleSkills, s.profile.FewShotCount); len(examples) > 0 {
			sections = append(sections, formatPromptFewShots(examples))
		}
	}
	return sections
}

// allSkills returns all skills in name order (full mode).
func (s *exposureState) allSkills() []*Skill {
	names := make([]string, 0, len(s.skills))
	for name := range s.skills {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]*Skill, 0, len(names))
	for _, name := range names {
		if skill := s.skills[name]; skill != nil {
			out = append(out, skill)
		}
	}
	return out
}

func (s *exposureState) disabledWritesHint() string {
	if s.catalog.DisabledWrites <= 0 {
		return ""
	}
	return strconv.Itoa(s.catalog.DisabledWrites) +
		" write tools are disabled. If needed, explain how to enable them in chat settings."
}

// closedAreasHint names the data areas that are closed to the model. Without
// it the model would take missing tools for missing data.
func (s *exposureState) closedAreasHint() string {
	if s.catalog.RightsUnavailable {
		return "## User settings unavailable\nThe user's settings could not be loaded, so the tools for the user's data are missing in this answer. If the request needs them, say that this is a temporary problem and suggest to try again later; do not claim that the data does not exist."
	}
	if len(s.catalog.DisabledAreas) == 0 {
		return ""
	}
	lines := []string{"## Switched-off data areas", "The user switched off these data areas in the settings:"}
	for _, scope := range readScopes {
		if slices.Contains(s.catalog.DisabledAreas, scope.ID) {
			lines = append(lines, "- "+string(scope.ID)+": "+scope.Summary)
		}
	}
	return strings.Join(append(lines, "If the request needs one of them, say that the area is switched off and can be switched on in the chat settings; do not claim that the data does not exist."), "\n")
}

func (s *exposureState) toolDirectory() string {
	lines := []string{
		"## Tool directory",
		"All tools below are available. Tools without a loaded definition must be loaded with load_tools (by name or area) before calling them; loading does not count as a step. Tools marked [write] change the user's data; every change is previewed and confirmed by the user.",
	}
	if s.routeFirst {
		lines = append(lines, "Your first step in every answer is to choose tools: call load_tools with the names of all tools the request needs, including [write] tools when the user asks to create, change or delete something. Tools to follow up on your previous answer are offered in this step and can be called directly. Call answer_without_tools only if the request needs none of the user's data.")
	}
	for _, area := range s.catalog.Areas {
		tools := s.areaTools(area.Name)
		if len(tools) == 0 {
			continue
		}
		lines = append(lines, "", "### "+area.Name+": "+area.Description)
		for _, info := range tools {
			lines = append(lines, directoryLine(info))
		}
	}
	return strings.Join(lines, "\n")
}

func directoryLine(info ToolInfo) string {
	marker := ""
	if info.Write {
		marker = " [write]"
	}
	return "- " + info.Name + marker + ": " + info.Summary
}

func (s *exposureState) areaDirectory() string {
	lines := []string{
		"## Tool areas",
		"Use load_tools before calling area tools. Loading costs no step.",
	}
	if slices.ContainsFunc(s.catalog.Visible, func(info ToolInfo) bool { return info.Write }) {
		lines = append(lines, "Writes change user data and require preview and confirmation.")
	}
	if s.routeFirst {
		lines = append(lines, "Your first step in every answer is to choose areas: call load_tools with the areas the request needs. Tools to follow up on your previous answer are offered in this step and can be called directly. Call answer_without_tools only if the request needs none of the user's data.")
	}
	for _, area := range s.catalog.Areas {
		reads, writes := 0, 0
		for _, info := range s.catalog.Visible {
			if info.Area != area.Name {
				continue
			}
			if info.Write {
				writes++
			} else {
				reads++
			}
		}
		if reads+writes == 0 {
			continue
		}
		lines = append(lines, fmt.Sprintf("- %s: %s (%d read, %d write tools)", area.Name, area.Description, reads, writes))
	}
	return strings.Join(lines, "\n")
}

// --- load_tools ---------------------------------------------------------------

type loadToolsArgs struct {
	Names []string `json:"names"`
	Areas []string `json:"areas"`
}

type unavailableTool struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

type loadedArea struct {
	Area  string   `json:"area"`
	Tools []string `json:"tools"`
	Skill string   `json:"skill,omitempty"`
}

type loadToolsResult struct {
	Loaded             []string          `json:"loaded"`
	Unavailable        []unavailableTool `json:"unavailable,omitempty"`
	NotLoadedForBudget []string          `json:"not_loaded_for_budget,omitempty"`
	Evicted            []string          `json:"evicted,omitempty"`
	Areas              []loadedArea      `json:"areas,omitempty"`
	Error              string            `json:"error,omitempty"`
}

// loadTools handles a load_tools call. It loads named tools and the tools of
// named areas with their Requires, evicting least recently used unprotected
// tools when the budget or max_tools is exceeded.
func (s *exposureState) loadTools(rawArgs string) loadToolsResult {
	s.loadCalls++
	result := loadToolsResult{Loaded: []string{}}
	if s.loadCalls > maxLoadToolsCallsPerTurn {
		result.Error = fmt.Sprintf("load_tools may be called at most %d times per answer; use the loaded tools or answer now", maxLoadToolsCallsPerTurn)
		return result
	}
	var args loadToolsArgs
	if strings.TrimSpace(rawArgs) != "" {
		if err := json.Unmarshal([]byte(rawArgs), &args); err != nil {
			result.Error = "invalid arguments: expected {\"names\": [...], \"areas\": [...]}"
			return result
		}
	}
	if len(args.Names) == 0 && len(args.Areas) == 0 {
		result.Error = "pass tool names or areas"
		return result
	}
	evictedBefore := len(s.evicted)
	requests := [][]string{}
	for _, name := range args.Names {
		name = strings.TrimSpace(name)
		if name == MetaToolLoadTools || name == MetaToolAnswerWithoutTools {
			continue
		}
		if _, ok := s.catalog.lookup(name); !ok {
			reason := s.catalog.Unavailable[name]
			if reason == "" {
				reason = ToolUnavailableUnknown
			}
			result.Unavailable = append(result.Unavailable, unavailableTool{Name: name, Reason: reason})
			continue
		}
		requests = append(requests, s.group(name))
	}
	for _, area := range args.Areas {
		area = strings.TrimSpace(area)
		tools := s.areaTools(area)
		if len(tools) == 0 {
			result.Unavailable = append(result.Unavailable, unavailableTool{Name: area, Reason: ToolUnavailableUnknown})
			continue
		}
		entry := loadedArea{Area: area}
		for _, info := range tools {
			entry.Tools = append(entry.Tools, directoryLine(info))
			requests = append(requests, s.group(info.Name))
		}
		result.Areas = append(result.Areas, entry)
	}
	// Tools loaded by this call are protected until it ends, so a later
	// group of the same call cannot evict them; groups that no longer fit
	// are reported as not loaded. Area tools come reads first.
	callProtected := []string{}
	defer func() {
		for _, name := range callProtected {
			delete(s.protected, name)
		}
	}()
	for _, names := range requests {
		if s.loadGroup(names, ToolSourceLoadTools) {
			for _, name := range names {
				if !slices.Contains(result.Loaded, name) {
					result.Loaded = append(result.Loaded, name)
				}
				if !s.protected[name] {
					s.protected[name] = true
					callProtected = append(callProtected, name)
				}
			}
			continue
		}
		for _, name := range s.newNames(names) {
			if !slices.Contains(result.NotLoadedForBudget, name) {
				result.NotLoadedForBudget = append(result.NotLoadedForBudget, name)
			}
		}
	}
	// Skill texts for loaded areas count toward P; they are returned in the
	// tool result and omitted when they do not fit.
	for idx := range result.Areas {
		texts := []string{}
		for _, name := range areaSkills[result.Areas[idx].Area] {
			if skill := s.skills[name]; skill != nil {
				texts = append(texts, skill.ToContextString())
			}
		}
		if len(texts) == 0 {
			continue
		}
		text := strings.Join(texts, "\n\n")
		tokens := (len(text) + 2) / 3
		if s.window <= 0 || s.currentTokens()+tokens+s.responseTokens()+exposureReserveTokens(s.window) <= s.window {
			result.Areas[idx].Skill = text
			s.skillTokens += tokens
		} else {
			result.Areas[idx].Skill = "omitted_for_budget"
		}
	}
	result.Evicted = append(result.Evicted, s.evicted[evictedBefore:]...)
	return result
}

// correctLoadAnswers makes the new load_tools results agree with the offer.
// loadTools cannot know how much room the conversation leaves, so fitting the
// request may evict a tool it has just reported as loaded. The model must learn
// that instead of relying on a tool it does not have.
func (s *exposureState) correctLoadAnswers(messages []conversationMessage) ([]conversationMessage, bool) {
	corrected := false
	// Only the results of the last step are new. Earlier answers were true.
	for i, msg := range slices.Backward(messages) {
		if msg.Role == "assistant" {
			break
		}
		var result loadToolsResult
		if !msg.IsMeta || json.Unmarshal([]byte(msg.Content), &result) != nil {
			continue
		}
		loaded := []string{}
		for _, name := range result.Loaded {
			if slices.Contains(s.loaded, name) {
				loaded = append(loaded, name)
			} else if !slices.Contains(result.NotLoadedForBudget, name) {
				result.NotLoadedForBudget = append(result.NotLoadedForBudget, name)
			}
		}
		if len(loaded) == len(result.Loaded) {
			continue
		}
		if !corrected {
			messages, corrected = slices.Clone(messages), true
		}
		result.Loaded = loaded
		messages[i].Content = marshalResult(result)
	}
	return messages, corrected
}

// loadForEntity loads the read tools for the entity type of a resolve_entity
// call (rawArgs are its arguments, result its result text) when the call
// found something. They only take the place of the core fill; tools that do
// not fit are left out, and the model can still load them with load_tools.
func (s *exposureState) loadForEntity(rawArgs, result string) {
	if s.mode == ExposureFull {
		return
	}
	var args struct {
		EntityType string `json:"entity_type"`
	}
	if json.Unmarshal([]byte(rawArgs), &args) != nil {
		return
	}
	var found struct {
		Matches *[]json.RawMessage `json:"matches"`
	}
	if json.Unmarshal([]byte(result), &found) == nil && found.Matches != nil && len(*found.Matches) == 0 {
		return
	}
	for _, name := range entityReadTools[args.EntityType] {
		if info, ok := s.catalog.lookup(name); ok && !info.Write {
			s.loadGroupEvicting(s.group(name), ToolSourceEntity, s.evictCoreFill)
		}
	}
}

// loadGroup loads names with the given source, evicting as needed. Tools of
// the group itself are never evicted for it.
func (s *exposureState) loadGroup(names []string, source string) bool {
	return s.loadGroupEvicting(names, source, s.evictOne)
}

// loadGroupEvicting loads names with the given source and makes room with
// evict. A loaded core-fill tool that is asked for takes the new source, so
// it is no longer the first to be evicted.
func (s *exposureState) loadGroupEvicting(names []string, source string, evict func() (string, bool)) bool {
	fresh := s.newNames(names)
	for _, name := range names {
		if slices.Contains(s.loaded, name) {
			s.clock++
			s.lastUsed[name] = s.clock
			if s.source[name] == ToolSourceCoreFill && source != ToolSourceCoreFill {
				s.source[name] = source
			}
		}
	}
	if len(fresh) == 0 {
		return true
	}
	snapshotLoaded := slices.Clone(s.loaded)
	snapshotSource := maps.Clone(s.source)
	snapshotLastUsed := maps.Clone(s.lastUsed)
	snapshotEvicted := slices.Clone(s.evicted)
	for _, name := range fresh {
		s.add(name, source)
	}
	// Protect the group while making room for it.
	saved := map[string]bool{}
	for _, name := range names {
		saved[name] = s.protected[name]
		s.protected[name] = true
	}
	defer func() {
		for name, was := range saved {
			if !was {
				delete(s.protected, name)
			}
		}
	}()
	limit := s.groupLimit(names)
	for len(s.loaded) > limit || !s.fits() {
		if _, ok := evict(); !ok {
			// Restore the offer: nothing is evicted for a load that fails.
			s.loaded, s.source, s.lastUsed, s.evicted = snapshotLoaded, snapshotSource, snapshotLastUsed, snapshotEvicted
			return false
		}
	}
	return true
}

// buildPreselection derives the preselection candidates of a turn: the
// previous turn's tools and the language-neutral core read tools. The message
// text does not influence it, so all UI languages are treated the same.
func buildPreselection(profile *ModelProfile, previousTurn []string) preselection {
	return preselection{
		PreviousTurn: slices.Clone(previousTurn),
		CoreFill:     unroutedCoreReadTools(profile),
	}
}

// switchToIndex runs the rest of a full-mode turn in index mode when trimming
// the history did not make the request fit. Tools called so far stay loaded.
func (s *exposureState) switchToIndex() {
	if s.mode != ExposureFull {
		return
	}
	p := s.pre
	called := []string{}
	for _, name := range s.loaded {
		if s.protected[name] {
			called = append(called, name)
		}
	}
	s.mode = ExposureIndex
	s.reason = "full_did_not_fit"
	s.loaded = nil
	s.source = map[string]string{}
	s.lastUsed = map[string]int{}
	s.initKit(FirstStepNone)
	// The turn started in full mode, where every tool is part of the offer,
	// so tools called so far keep the core source.
	for _, name := range called {
		s.add(name, ToolSourceCore)
		s.protected[name] = true
	}
	s.preselect(p)
}

// toolsLoadedEvent describes the current offer.
func (s *exposureState) toolsLoadedEvent(messageID string, offered []llmwire.ToolDefinition) SSEEvent {
	names := make([]string, 0, len(offered))
	sources := map[string]string{}
	for _, def := range offered {
		names = append(names, def.Name)
		if source := s.source[def.Name]; source != "" {
			sources[def.Name] = source
		}
	}
	firstStep := ""
	if s.mode != ExposureFull {
		firstStep = s.firstStep()
	}
	return SSEEvent{
		Type:            EventToolsLoaded,
		ID:              messageID,
		Tools:           names,
		Mode:            s.mode,
		PreselectedFrom: sources,
		Evicted:         slices.Clone(s.evicted),
		Reason:          s.reason,
		FirstStep:       firstStep,
	}
}
