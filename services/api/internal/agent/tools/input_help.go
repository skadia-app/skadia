package tools

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

// InputHelp says how a tool answers arguments it cannot use. The zero value
// only tells the model that its arguments are invalid.
type InputHelp struct {
	// Explain names the field and the rule of the schema it breaks.
	Explain bool
	// OnlyAnswer replaces every other answer to invalid arguments.
	OnlyAnswer agent.ToolInputError
	// Correct comes before Explain. It recognises arguments that deserve an
	// answer of their own and returns nothing for all others.
	Correct func(args json.RawMessage) agent.ToolInputError
	// Numbers are top-level number fields that are named when their exponent
	// is out of range. Other arguments may contain arbitrary keys, including
	// inside nested selections.
	Numbers []string
	// Verify has the last word, for rules a schema cannot hold. err is what is
	// wrong so far, or nil.
	Verify func(args json.RawMessage, err error) error
}

// explained is the help of a tool whose schema says all there is to say.
var explained = InputHelp{Explain: true}

// explainedWith adds the reading of the arguments to the schema.
func explainedWith[T any](parse func(json.RawMessage) (T, error)) InputHelp {
	return InputHelp{Explain: true, Verify: func(args json.RawMessage, err error) error {
		if err != nil {
			return agent.ToolInputError("arguments must be a valid JSON object with finite numbers")
		}
		_, err = parse(args)
		return err
	}}
}

// ValidateToolArgs validates call arguments against the tool's input schema.
func ValidateToolArgs(tool *Tool, args json.RawMessage) error {
	return validateArgs(tool.Name, tool.Input, tool.InputSchema, args)
}

func validateArgs(toolName string, help InputHelp, schema json.RawMessage, args json.RawMessage) error {
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	if err := validateSchema(toolName, schema); err != nil {
		return err
	}
	var schemaDoc any
	if err := json.Unmarshal(schema, &schemaDoc); err != nil {
		return err
	}
	compiler := jsonschema.NewCompiler()
	url := fmt.Sprintf("agent/tools/%s.args.schema.json", toolName)
	if err := compiler.AddResource(url, schemaDoc); err != nil {
		return err
	}
	compiled, err := compiler.Compile(url)
	if err != nil {
		return err
	}
	return help.validate(compiled, args)
}

func (h InputHelp) validate(compiled *jsonschema.Schema, args json.RawMessage) error {
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(args))
	extreme := err == nil && hasExtremeExponent(instance)
	if err == nil && !extreme {
		err = compiled.Validate(instance)
	}
	switch {
	case h.OnlyAnswer != "":
		if err != nil || extreme {
			return h.OnlyAnswer
		}
		return nil
	case extreme:
		return h.exponentError(instance)
	}
	if invalid, ok := errors.AsType[*jsonschema.ValidationError](err); ok {
		if h.Correct != nil {
			if answer := h.Correct(args); answer != "" {
				return answer
			}
		}
		if h.Explain {
			return schemaInputError(compiled, invalid)
		}
	}
	if h.Verify != nil {
		return h.Verify(args, err)
	}
	return agent.ArgumentError(err)
}

func (h InputHelp) exponentError(instance any) agent.ToolInputError {
	fields, _ := instance.(map[string]any)
	for _, field := range h.Numbers {
		if n, ok := fields[field].(json.Number); ok && hasExtremeExponent(n) {
			return distanceRangeError(field)
		}
	}
	return "number exponent is out of range"
}

// The schema validator compares JSON numbers as big.Rat. Its decimal
// conversion can fail for extreme exponents, including fractional digits
// that push the effective exponent below the lower limit.
func hasExtremeExponent(value any) bool {
	switch v := value.(type) {
	case json.Number:
		const limit = 1000
		mantissa := v.String()
		var exponent int64
		if i := strings.IndexAny(mantissa, "eE"); i >= 0 {
			n, err := strconv.ParseInt(mantissa[i+1:], 10, 32)
			if err != nil || n < -limit || n > limit {
				return true
			}
			mantissa, exponent = mantissa[:i], n
		}
		if _, fraction, ok := strings.Cut(mantissa, "."); ok {
			return exponent-int64(len(fraction)) < -limit
		}
	case []any:
		return slices.ContainsFunc(v, hasExtremeExponent)
	case map[string]any:
		for _, child := range v {
			if hasExtremeExponent(child) {
				return true
			}
		}
	}
	return false
}

// Report one correction at a time. Only schema-defined names and constraints
// may reach the model, never a supplied property name or rejected value.
func schemaInputError(schema *jsonschema.Schema, invalid *jsonschema.ValidationError) agent.ToolInputError {
	for len(invalid.Causes) > 0 {
		invalid = invalid.Causes[0]
	}
	if len(invalid.InstanceLocation) == 0 {
		return translateRootSchemaInputError(invalid.ErrorKind)
	}
	path, inArray, ok := resolveSchemaInputPath(schema, invalid.InstanceLocation)
	if !ok {
		return "arguments contain an unknown field"
	}
	return translateFieldSchemaInputError(path, inArray, invalid.ErrorKind)
}

func resolveSchemaInputPath(schema *jsonschema.Schema, location []string) ([]string, bool, bool) {
	cur := schema
	var path []string
	var inArray bool
	for _, seg := range location {
		// A reference can name another one.
		for hops := 0; cur != nil && cur.Ref != nil && hops < 16; hops++ {
			cur = cur.Ref
		}
		if cur == nil {
			break
		}
		if prop := cur.Properties[seg]; prop != nil {
			path = append(path, seg)
			cur = prop
			continue
		}
		if cur.Items2020 != nil {
			inArray = true
			cur = cur.Items2020
			continue
		}
		if item, ok := cur.Items.(*jsonschema.Schema); ok && item != nil {
			inArray = true
			cur = item
			continue
		}
		// The caller made up the name of an entry, so it is not repeated.
		if entry, ok := cur.AdditionalProperties.(*jsonschema.Schema); ok && entry != nil {
			inArray = true
			cur = entry
			continue
		}
		return nil, false, false
	}
	return path, inArray, len(path) > 0
}

func translateRootSchemaInputError(errorKind jsonschema.ErrorKind) agent.ToolInputError {
	if required, ok := errorKind.(*kind.Required); ok && len(required.Missing) > 0 {
		return agent.ToolInputError(required.Missing[0] + " is required")
	}
	if _, ok := errorKind.(*kind.AdditionalProperties); ok {
		return "arguments contain an unknown field"
	}
	return "arguments must be an object"
}

func translateFieldSchemaInputError(path []string, inArray bool, errorKind jsonschema.ErrorKind) agent.ToolInputError {
	field := strings.Join(path, ".")
	if _, ok := errorKind.(*kind.AdditionalProperties); ok {
		return agent.ToolInputError(field + " contains an unknown field")
	}
	if required, ok := errorKind.(*kind.Required); ok && len(required.Missing) > 0 {
		return agent.ToolInputError(field + "." + required.Missing[0] + " is required")
	}
	if path[len(path)-1] == "country_codes" {
		if !inArray {
			return "country_codes must be an array of two-letter codes"
		}
		return "country_codes must contain two-letter codes"
	}
	switch rule := errorKind.(type) {
	case *kind.Type:
		want := strings.Join(slices.Sorted(slices.Values(rule.Want)), " or ")
		if inArray {
			return agent.ToolInputError(field + " entries must be " + want)
		}
		return agent.ToolInputError(field + " must be " + want)
	case *kind.Enum:
		return agent.ToolInputError(field + " must be a listed value")
	case *kind.Minimum:
		switch rule.Want.Sign() {
		case 0:
			return agent.ToolInputError(field + " must be non-negative")
		case -1:
			return agent.ToolInputError(field + " must be at least " + rule.Want.RatString())
		}
		return agent.ToolInputError(field + " must be positive")
	case *kind.Maximum:
		return agent.ToolInputError(field + " must be at most " + rule.Want.RatString())
	case *kind.MinLength, *kind.MinProperties:
		return agent.ToolInputError(field + " must not be empty")
	case *kind.MinItems:
		if rule.Want == 1 {
			return agent.ToolInputError(field + " must not be empty")
		}
		return agent.ToolInputError(fmt.Sprintf("%s must contain at least %d entries", field, rule.Want))
	case *kind.MaxItems:
		return agent.ToolInputError(fmt.Sprintf("%s must contain at most %d entries", field, rule.Want))
	}
	return agent.ToolInputError(field + " has an invalid value")
}
