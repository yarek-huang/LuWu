package preflight_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/yarek-huang/LuWu/internal/preflight"
)

// TestInjectedContentWithoutAuthorizationIsNeverRendered covers the assembly
// side of the authorisation gate. The renderer decides by the structured flag,
// so bytes that reached the input without an authorisation are dropped before
// they can be written into the document — whatever those bytes happen to say.
func TestInjectedContentWithoutAuthorizationIsNeverRendered(t *testing.T) {
	const injected = "injected body that was never authorised"

	t.Run("a sensitive material with bytes but no authorisation is skipped", func(t *testing.T) {
		in := baseInput()
		in.Materials[0].Sensitivity = "sensitive"
		in.Materials[0].Authorized = false
		in.Materials[0].Content = []byte(injected)
		plan, snapshot := preflight.Build(in)
		if plan.Verdict != preflight.VerdictBlocked {
			t.Fatalf("verdict = %s", plan.Verdict)
		}
		if codes := strings.Join(blockerCodes(plan), ","); !strings.Contains(codes, preflight.BlockerSensitiveMaterial) {
			t.Fatalf("blockers = %s", codes)
		}
		if plan.Materials[0].Included || plan.Materials[0].RenderedBytes != 0 {
			t.Fatalf("material = %+v", plan.Materials[0])
		}
		if len(plan.Omissions) != 1 || plan.Omissions[0].Reason != preflight.OmitUnauthorized {
			t.Fatalf("omissions = %+v", plan.Omissions)
		}
		if bytes.Contains(snapshot.Rendered, []byte(injected)) {
			t.Fatalf("injected unauthorised bytes reached the rendered context:\n%s", snapshot.Rendered)
		}
	})

	t.Run("a material that is not sensitive is skipped just the same", func(t *testing.T) {
		in := baseInput()
		in.Materials[0].Authorized = false
		in.Materials[0].Content = []byte(injected)
		plan, snapshot := preflight.Build(in)
		if plan.Verdict != preflight.VerdictBlocked {
			t.Fatalf("verdict = %s", plan.Verdict)
		}
		if codes := strings.Join(blockerCodes(plan), ","); !strings.Contains(codes, preflight.BlockerMaterialNotAuthorized) {
			t.Fatalf("blockers = %s", codes)
		}
		if plan.Materials[0].Included || plan.Materials[0].RenderedBytes != 0 {
			t.Fatalf("material = %+v", plan.Materials[0])
		}
		if len(plan.Omissions) != 1 || plan.Omissions[0].Reason != preflight.OmitUnauthorized {
			t.Fatalf("omissions = %+v", plan.Omissions)
		}
		if bytes.Contains(snapshot.Rendered, []byte(injected)) {
			t.Fatalf("injected unauthorised bytes reached the rendered context:\n%s", snapshot.Rendered)
		}
	})

	t.Run("the same bytes are rendered once the material is authorised", func(t *testing.T) {
		in := baseInput()
		in.Materials[0].Sensitivity = "sensitive"
		in.Materials[0].Authorized = true
		in.Materials[0].Content = []byte(injected)
		plan, snapshot := preflight.Build(in)
		if !plan.Ready() {
			t.Fatalf("blockers = %v", blockerCodes(plan))
		}
		if !plan.Materials[0].Included {
			t.Fatalf("material = %+v", plan.Materials[0])
		}
		if !bytes.Contains(snapshot.Rendered, []byte(injected)) {
			t.Fatalf("an authorised body is missing from the rendered context:\n%s", snapshot.Rendered)
		}
	})

	t.Run("the plan itself never carries a body, authorised or not", func(t *testing.T) {
		in := baseInput()
		in.Materials[0].Sensitivity = "sensitive"
		in.Materials[0].Authorized = true
		in.Materials[0].Content = []byte(injected)
		plan, _ := preflight.Build(in)
		for _, sec := range append(append([]preflight.MaterialSection{}, plan.Materials...), plan.Sensitive...) {
			if strings.Contains(sec.Name+sec.SourceRef+sec.ContentDigest, injected) {
				t.Fatalf("material section = %+v", sec)
			}
		}
	})
}
