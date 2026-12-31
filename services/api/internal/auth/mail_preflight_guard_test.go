package auth

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// Inspect source rather than invoking account handlers: this protects mutation
// ordering without database, network, SMTP, or account side effects.
func TestLinkMailPreflightBeforeAccountMutations(t *testing.T) {
	for _, tc := range []struct{ file, handler, mutation, send string }{
		{"handler_admin.go", "AdminResetPassword", "RevokeAllUserTokens", "SendResetEmail"},
		{"handler_delete_account.go", "DeleteAccount", "Begin", "SendDeletionEmail"},
		{"handler_admin_create.go", "AdminCreateUser", "CreateInvitedUserSeeded", "SendInviteEmail"},
		{"handler_change_email.go", "ChangeEmail", "CheckEmailCollision", "SendChangeEmailVerification"},
		{"handler_register.go", "Register", "CheckEmailCollision", "SendVerificationEmail"},
		{"handler_register.go", "ResendVerification", "CreateEmailToken", "SendVerificationEmail"},
		{"handler_register.go", "ResendVerificationByEmail", "CreateEmailToken", "SendVerificationEmail"},
		{"handler_password.go", "ForgotPassword", "CreateEmailToken", "SendResetEmail"},
	} {
		t.Run(tc.handler, func(t *testing.T) {
			fn := mailPreflightFunction(t, tc.file, tc.handler)
			var prepared, mutation token.Pos
			var snapshot, errorName string
			preflights, sends := 0, 0
			ast.Inspect(fn, func(n ast.Node) bool {
				if assign, ok := n.(*ast.AssignStmt); ok && len(assign.Lhs) > 0 {
					for _, rhs := range assign.Rhs {
						if call, ok := rhs.(*ast.CallExpr); ok && mailPreflightCallName(call) == "prepareLinkEmail" {
							prepared = call.Pos()
							preflights++
							if len(assign.Lhs) == 2 {
								if id, ok := assign.Lhs[1].(*ast.Ident); ok {
									errorName = id.Name
								}
							}
							if id, ok := assign.Lhs[0].(*ast.Ident); ok {
								snapshot = id.Name
							}
						}
					}
				}
				if call, ok := n.(*ast.CallExpr); ok && mailPreflightCallName(call) == tc.mutation && mutation == 0 {
					mutation = call.Pos()
				}
				return true
			})
			if preflights != 1 || prepared == 0 || mutation == 0 || prepared >= mutation {
				t.Fatal("validated link snapshot must be captured before the first account mutation")
			}
			guarded := false
			ast.Inspect(fn, func(n ast.Node) bool {
				if branch, ok := n.(*ast.IfStmt); ok && branch.Pos() > prepared && branch.End() < mutation && mailPreflightSource(t, branch.Cond) == errorName+" != nil" {
					ast.Inspect(branch.Body, func(n ast.Node) bool {
						if _, ok := n.(*ast.ReturnStmt); ok {
							guarded = true
						}
						return true
					})
				}
				if call, ok := n.(*ast.CallExpr); ok && mailPreflightCallName(call) == tc.send {
					sends++
					sel := call.Fun.(*ast.SelectorExpr)
					id, ok := sel.X.(*ast.Ident)
					if !ok || id.Name != snapshot {
						t.Error("queueing must use the preflight snapshot, not re-read mail settings")
					}
				}
				return true
			})
			if sends != 1 {
				t.Errorf("expected one snapshot send, got %d", sends)
			}
			if !guarded {
				t.Error("failed preflight must return before account mutation")
			}
		})
	}
}

func mailPreflightFunction(t *testing.T, name, function string) *ast.FuncDecl {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == function {
			return fn
		}
	}
	t.Fatalf("missing function %s in %s", function, name)
	return nil
}

func mailPreflightCallName(call *ast.CallExpr) string {
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		return sel.Sel.Name
	}
	return ""
}

func mailPreflightSource(t *testing.T, n ast.Node) string {
	t.Helper()
	var buf bytes.Buffer
	if err := format.Node(&buf, token.NewFileSet(), n); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestLinkMailPreflightRetainsOptionalAndManualPaths(t *testing.T) {
	for _, tc := range []struct {
		file, handler, condition string
		inElse                   bool
	}{
		{"handler_register.go", "Register", "!isBootstrap && smtpConfigured", false},
		{"handler_delete_account.go", "DeleteAccount", "h.Mailer.IsConfigured() && user.Email != nil", false},
		{"handler_admin.go", "AdminResetPassword", "req.SendEmail", false},
		{"handler_admin_create.go", "AdminCreateUser", "req.Password != nil", true},
	} {
		t.Run(tc.handler, func(t *testing.T) {
			fn := mailPreflightFunction(t, tc.file, tc.handler)
			matched := false
			ast.Inspect(fn, func(n ast.Node) bool {
				branch, ok := n.(*ast.IfStmt)
				if !ok || mailPreflightSource(t, branch.Cond) != tc.condition {
					return true
				}
				var body ast.Node = branch.Body
				if tc.inElse {
					body = branch.Else
				}
				if body != nil && strings.Contains(mailPreflightSource(t, body), "prepareLinkEmail()") {
					matched = true
				}
				return true
			})
			if !matched {
				t.Error("preflight must stay inside the mail-required branch")
			}
		})
	}
}

func TestPublicLinkMailPreflightPreservesNeutralResponse(t *testing.T) {
	for _, tc := range []struct{ file, handler string }{
		{"handler_password.go", "ForgotPassword"},
		{"handler_register.go", "ResendVerificationByEmail"},
	} {
		t.Run(tc.handler, func(t *testing.T) {
			fn := mailPreflightFunction(t, tc.file, tc.handler)
			var response, work token.Pos
			ast.Inspect(fn, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok && mailPreflightCallName(call) == "later" {
					work = call.Pos()
				}
				if call, ok := n.(*ast.CallExpr); ok && mailPreflightCallName(call) == "WriteJSONNoCache" {
					text := mailPreflightSource(t, call)
					if strings.Contains(text, "http.StatusOK") && strings.Contains(text, `"status": "ok"`) {
						response = call.Pos()
					}
				}
				return true
			})
			if response == 0 || work == 0 || response >= work {
				t.Error("neutral response must precede background work")
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				g, ok := n.(*ast.CallExpr)
				if !ok || mailPreflightCallName(g) != "later" {
					return true
				}
				if strings.Contains(mailPreflightSource(t, g), "WriteJSON") {
					t.Error("background mail preflight must not alter public response")
				}
				return true
			})
		})
	}
}

func TestLinkMailSendersUseSnapshotPayload(t *testing.T) {
	for method, path := range map[string]string{
		"SendVerificationEmail":       "/verify-email",
		"SendResetEmail":              "/reset-password",
		"SendInviteEmail":             "/reset-password",
		"SendChangeEmailVerification": "/confirm-email-change",
		"SendDeletionEmail":           "/cancel-deletion",
	} {
		t.Run(method, func(t *testing.T) {
			fn := mailPreflightFunction(t, "mail.go", method)
			if got := mailPreflightSource(t, fn.Recv.List[0].Type); got != "*linkMailer" {
				t.Fatalf("sender must require a prepared snapshot: %s", got)
			}
			body := mailPreflightSource(t, fn.Body)
			if strings.Contains(body, "AppURL()") || !strings.Contains(body, "m.payload(") || !strings.Contains(body, `"`+path+`"`) || !strings.Contains(body, "m.mailer.sendOrEnqueue(") {
				t.Error("sender must queue payload from its validated snapshot")
			}
		})
	}
}

// Registration admission, URL preflight, and notification scheduling must use
// one SMTP observation, even if an administrator changes settings mid-request.
func TestRegistrationMailChecksUseSingleSnapshot(t *testing.T) {
	fn := mailPreflightFunction(t, "handler_register.go", "Register")
	var snapshot token.Pos
	reads, assignments := 0, 0
	ast.Inspect(fn, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && mailPreflightCallName(call) == "IsConfigured" {
			reads++
		}
		if assign, ok := n.(*ast.AssignStmt); ok {
			for _, lhs := range assign.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name == "smtpConfigured" {
					assignments++
					if mailPreflightSource(t, assign) == "smtpConfigured := h.Mailer.IsConfigured()" {
						snapshot = assign.End()
					}
				}
			}
		}
		return true
	})
	if reads != 1 || assignments != 1 || snapshot == 0 {
		t.Fatalf("registration must capture SMTP availability exactly once: reads=%d assignments=%d", reads, assignments)
	}
	for _, tc := range []struct{ condition, operation string }{
		{`mode == "open" && !smtpConfigured`, `"smtp_not_configured"`},
		{"!isBootstrap && smtpConfigured", "prepareLinkEmail()"},
		{"smtpConfigured", "h.later(func() { h.notifyAdminsNewRegistration(user) })"},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			matched := false
			ast.Inspect(fn, func(n ast.Node) bool {
				if branch, ok := n.(*ast.IfStmt); ok && branch.Pos() > snapshot && mailPreflightSource(t, branch.Cond) == tc.condition {
					body := strings.Join(strings.Fields(mailPreflightSource(t, branch.Body)), " ")
					matched = matched || strings.Contains(body, tc.operation)
				}
				return true
			})
			if !matched {
				t.Error("registration mail decision must use the captured SMTP availability")
			}
		})
	}
}
