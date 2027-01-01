package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"slices"
)

type ExternalReadPolicy string

const (
	ExternalReadPolicyManualConfirm ExternalReadPolicy = "manual_confirm"
)

type ExternalReadRequirement struct {
	Policy  ExternalReadPolicy
	Purpose string
}

// errExternalReadConfirmNeeded is an internal sentinel returned by read tools
// during Pass 1 when an external lookup requires interactive user confirmation
// via ConfirmationManager + SSE. Tools return this ONLY when
// hasInteractiveExternalConfirm(ctx) is true.
type errExternalReadConfirmNeeded struct {
	ToolName string
	Purpose  string
	Summary  string
	Preview  map[string]any
	// Plan is what the user is asked to release, as a comparable value.
	// It lives in memory for this one question and reaches nobody else.
	Plan any
}

func (e *errExternalReadConfirmNeeded) Error() string {
	return "external read requires user confirmation: " + e.Purpose
}

type interactiveExternalConfirmCtxKey struct{}

type externalReadApproval struct {
	ToolName string
	Purpose  string
	Plan     any
}

type externalReadApprovalCtxKey struct{}

func withInteractiveExternalConfirm(ctx context.Context) context.Context {
	return context.WithValue(ctx, interactiveExternalConfirmCtxKey{}, true)
}

func hasInteractiveExternalConfirm(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(interactiveExternalConfirmCtxKey{}).(bool)
	return v
}

func withExternalReadApproval(ctx context.Context, toolName, purpose string, plan any) context.Context {
	return context.WithValue(ctx, externalReadApprovalCtxKey{}, externalReadApproval{
		ToolName: toolName,
		Purpose:  purpose,
		Plan:     plan,
	})
}

func hasExternalReadApproval(ctx context.Context, toolName, purpose string) bool {
	_, ok := approvedExternalRead(ctx, toolName, purpose)
	return ok
}

// approvedExternalRead returns the plan the user released. A tool that asked
// with a plan compares it with what it is about to send.
func approvedExternalRead(ctx context.Context, toolName, purpose string) (any, bool) {
	if ctx == nil {
		return nil, false
	}
	approval, ok := ctx.Value(externalReadApprovalCtxKey{}).(externalReadApproval)
	if !ok || approval.ToolName != toolName || (purpose != "" && approval.Purpose != purpose) {
		return nil, false
	}
	return approval.Plan, true
}

// withoutConsentArgs removes the fields of a read call that claim a consent and
// writes numbers in one form: 5.0 becomes 5, which integer fields of a tool can
// read. Consent only ever comes from the answer to a question.
func withoutConsentArgs(args json.RawMessage) json.RawMessage {
	value, err := decodeReadArgs(args)
	in, ok := value.(map[string]any)
	if err != nil || !ok {
		return slices.Clone(args)
	}
	for _, key := range []string{"consent_token", "external_consent_token", "confirmed", "user_confirmed"} {
		delete(in, key)
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return slices.Clone(args)
	}
	return raw
}

// decodeReadArgs decodes arguments without rounding a number.
func decodeReadArgs(args json.RawMessage) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("more than one JSON value")
	}
	return plainNumbers(value), nil
}

func plainNumbers(value any) any {
	switch v := value.(type) {
	case json.Number:
		return plainNumber(v)
	case []any:
		for i, child := range v {
			v[i] = plainNumbers(child)
		}
	case map[string]any:
		for key, child := range v {
			v[key] = plainNumbers(child)
		}
	}
	return value
}

// plainNumber writes a number the usual way, 4.2e2 as 420, if that is exactly
// the same number. Any other keeps the notation it was sent in, so that it is
// neither shown nor used as another value and the schema can refuse it.
func plainNumber(number json.Number) json.Number {
	exact, ok := new(big.Rat), !hasExtremeExponent(number)
	if ok {
		_, ok = exact.SetString(number.String())
	}
	if !ok {
		return number
	}
	if exact.IsInt() && exact.Num().IsInt64() {
		return json.Number(exact.Num().String())
	}
	if f, err := number.Float64(); err == nil {
		raw, err := json.Marshal(f)
		if plain, ok := new(big.Rat).SetString(string(raw)); err == nil && ok && plain.Cmp(exact) == 0 {
			return json.Number(raw)
		}
	}
	return number
}
