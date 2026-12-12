package llmwire

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// A Rule omits one optional field (possibly only at a particular value).
// max_tokens instead moves the original budget to max_completion_tokens.
// Remove reverses a previously learned budget mapping.
type Rule struct {
	Name, Value string
	Remove      bool
	Version     int64
}

type requestBody interface {
	apply(Rule) bool
	value(string) string
}

func numberKey(n *float64) string {
	if n == nil {
		return ""
	}
	key, _ := json.Marshal(n)
	return string(key)
}

func (b *chatCompletionBody) value(name string) string {
	switch name {
	case "reasoning_effort":
		return b.ReasoningEffort
	case "temperature":
		return numberKey(b.Temperature)
	case "top_p":
		return numberKey(b.TopP)
	case "presence_penalty":
		return numberKey(b.PresencePenalty)
	}
	return ""
}

func (b *anthropicRequest) value(name string) string {
	switch name {
	case "temperature":
		return numberKey(b.Temperature)
	case "top_p":
		return numberKey(b.TopP)
	}
	return ""
}

func omit[T any](field **T) bool {
	sent := *field != nil
	*field = nil
	return sent
}

func (b *anthropicRequest) apply(r Rule) bool {
	if r.Remove || r.Value != "" && r.Value != b.value(r.Name) {
		return false
	}
	switch r.Name {
	case "temperature":
		return omit(&b.Temperature)
	case "top_p":
		return omit(&b.TopP)
	}
	return false
}

func (b *chatCompletionBody) apply(r Rule) bool {
	if r.Value != "" && r.Value != b.value(r.Name) {
		return false
	}
	if r.Remove {
		if r.Name != "max_tokens" || b.MaxCompletionTokens == nil {
			return false
		}
		b.MaxTokens, b.MaxCompletionTokens = b.MaxCompletionTokens, nil
		return true
	}
	switch r.Name {
	case "max_tokens":
		if b.MaxTokens == nil {
			return false
		}
		b.MaxCompletionTokens, b.MaxTokens = b.MaxTokens, nil
		return true
	case "temperature":
		return omit(&b.Temperature)
	case "top_p":
		return omit(&b.TopP)
	case "presence_penalty":
		return omit(&b.PresencePenalty)
	case "parallel_tool_calls":
		return omit(&b.ParallelToolCalls)
	case "stream_options":
		return omit(&b.StreamOptions)
	case "reasoning_effort":
		sent := b.ReasoningEffort != ""
		b.ReasoningEffort = ""
		return sent
	}
	return false
}

const (
	optionValue = `(?:low|medium|high|[-+]?(?:[0-9]+[.]?[0-9]*|[.][0-9]+)(?:e[-+]?[0-9]+)?)`
	option      = `(?:temperature|top_p|presence_penalty|parallel_tool_calls|stream_options|reasoning_effort|max_tokens|max_completion_tokens)`
	optionList  = option + `(?:(?:, *(?:and )?| and )` + option + `)*`
	unsupported = `(?:unsupported|unknown|unrecognized|not supported|not enabled|disabled|not allowed)`
)

var (
	fieldPrefix     = regexp.MustCompile(`^(?:the following )?` + unsupported + ` (?:parameters?|arguments?|fields?|options?|request arguments?)(?: provided)?:? +(` + optionList + `)(?: (?:is|are) not supported(?: (?:with|by|for) this model)?)?$`)
	fieldSuffix     = regexp.MustCompile(`^(?:(?:the )?(?:parameter|field|argument) )?(` + optionList + `) (?:is |are )?` + unsupported + `(?: (?:with|by|for|on) (?:this model|the model|models?/[^ ]+))?$`)
	fieldModel      = regexp.MustCompile(`^(?:this |the )?model (?:does not|doesnt) support (` + optionList + `)$`)
	valuePrefix     = regexp.MustCompile(`^unsupported value: +(` + optionList + `)$`)
	valueRejected   = regexp.MustCompile(`^(` + option + `) (?:value )?(` + optionValue + `) (?:is )?(?:unsupported|not supported|not enabled|disabled)(?: (?:with|by|for|on) this model)?$`)
	valueSuffix     = regexp.MustCompile(`^(?:unsupported value: +)?(` + option + `) does not support (?:(?:the )?value )?(` + optionValue + `)(?: (?:with|for|on) this model)?$`)
	valueFor        = regexp.MustCompile(`^(?:unsupported|invalid) value(?:[: ]+(` + optionValue + `))? for (?:parameter )?(` + option + `)(?:: +(` + optionValue + `))?$`)
	useBudget       = regexp.MustCompile(`^(?:please )?(?:use max_tokens(?: instead(?: of max_completion_tokens)?)?|max_tokens (?:is )?required)$`)
	penaltyDisabled = regexp.MustCompile(`^penalty is not enabled(?: for (?:this model|[a-z0-9_./-]+))?$`)
	parameterName   = regexp.MustCompile(option)
	sentenceBreak   = regexp.MustCompile(`(?:[.!] +|[;\n]+)`)
	otherFailure    = regexp.MustCompile(`\b(?:authentication|unauthorized|permission|schema|context|content|range|between|minimum|maximum|must be|greater than|less than|api key|out of bounds)\b`)
)

// rejectedOptions accepts structured parameter errors and a narrow set of
// whole error sentences. Mentioning an option in a validation error is not
// evidence that the endpoint lacks support for it.
func rejectedOptions(raw []byte, body requestBody, mapped *Rule) []Rule {
	message := string(bytes.TrimSpace(raw))
	var param, code string
	var structuredValue bool
	if strings.HasPrefix(message, "{") {
		detail, err := providerError(raw)
		if err != nil {
			return nil
		}
		if detail == nil {
			detail = new(ChatError)
			if json.Unmarshal(raw, detail) != nil {
				return nil
			}
		}
		message, param = detail.Message, detail.Param
		switch strings.ToLower(detail.Type) {
		case "authentication_error", "permission_error", "content_filter", "invalid_schema", "context_length_exceeded":
			return nil
		}
		code = strings.ToLower(string(detail.Code))
		if code == "" {
			code = strings.ToLower(detail.Type)
		}
	}
	message = strings.ToLower(message)
	message = strings.NewReplacer("'", "", "\"", "", "\x60", "", "’", "", "‘", "").Replace(message)
	if otherFailure.MatchString(message) {
		return nil
	}

	var rules []Rule
	var rejectedMapping, requireLegacy bool
	add := func(name string, byValue bool, explicit string) {
		if structuredValue && (param == "" || name == param) {
			byValue = true
		}
		if name == "max_completion_tokens" {
			rejectedMapping = !byValue
			return
		}
		if name == "max_tokens" && mapped != nil {
			return
		}
		r := Rule{Name: name}
		if byValue {
			r.Value = body.value(name)
			if explicit != "" && name != "reasoning_effort" {
				value, err := strconv.ParseFloat(explicit, 64)
				if err != nil {
					return
				}
				explicit = numberKey(&value)
			}
			if r.Value == "" || explicit != "" && explicit != r.Value {
				return
			}
		}
		rules = append(rules, r)
	}
	switch code {
	case "unsupported_parameter", "unknown_parameter", "unrecognized_parameter", "disabled_parameter", "parameter_not_supported", "unsupported_argument":
		add(param, false, "")
	case "unsupported_value", "invalid_parameter_value":
		structuredValue = true
	case "", "invalid_request_error", "invalid_request", "invalid_argument", "invalid_value", "validation_error", "400", "422":
	default:
		return nil
	}

	var explicitParam bool
	for _, sentence := range sentenceBreak.Split(message, -1) {
		sentence = strings.Trim(strings.TrimSpace(sentence), ".!")
		if useBudget.MatchString(sentence) {
			requireLegacy = true
			continue
		}
		if penaltyDisabled.MatchString(sentence) {
			add("presence_penalty", false, "")
			continue
		}
		if match := valueSuffix.FindStringSubmatch(sentence); match != nil {
			explicitParam = explicitParam || match[1] == param
			add(match[1], true, match[2])
			continue
		}
		if match := valueRejected.FindStringSubmatch(sentence); match != nil {
			explicitParam = explicitParam || match[1] == param
			add(match[1], true, match[2])
			continue
		}
		if match := valueFor.FindStringSubmatch(sentence); match != nil {
			explicitParam = explicitParam || match[2] == param
			add(match[2], true, match[1]+match[3])
			continue
		}
		for _, pattern := range []*regexp.Regexp{fieldPrefix, fieldSuffix, fieldModel, valuePrefix} {
			if match := pattern.FindStringSubmatch(sentence); match != nil {
				for _, name := range parameterName.FindAllString(match[1], -1) {
					add(name, pattern == valuePrefix, "")
				}
				break
			}
		}
	}
	if structuredValue && !explicitParam {
		add(param, true, "")
	}
	if mapped != nil && requireLegacy && (rejectedMapping || strings.Contains(message, "instead of max_completion_tokens") || strings.Contains(message, "max_tokens is required")) {
		rules = append(rules, Rule{Name: "max_tokens", Remove: true, Version: mapped.Version})
	}
	return rules
}
