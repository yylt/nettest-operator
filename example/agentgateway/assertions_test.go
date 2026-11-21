package agentgateway

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	nettest "github.com/yylt/nettest-operator/api/v1alpha1"
	netcel "github.com/yylt/nettest-operator/internal/cel"
)

// These fixtures validate test expressions, not agentgateway behavior.
func TestAssertionFixtures(t *testing.T) {
	env, err := netcel.NewEnv()
	if err != nil {
		t.Fatal(err)
	}
	for scenario := range scenarios {
		output, err := exec.Command("kubectl", "kustomize", scenario).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", scenario, err, output)
		}
		for _, object := range decode(t, output) {
			if object.GetKind() != "HTTPSource" {
				continue
			}
			var src nettest.HTTPSource
			raw, _ := json.Marshal(object.Object)
			if err := json.Unmarshal(raw, &src); err != nil {
				t.Fatal(err)
			}
			for _, c := range src.Spec.Test.Cases {
				t.Run(scenario+"/"+c.Name, func(t *testing.T) {
					status := 200
					body := ""
					j := map[string]any{"mock": "nettest-agentgateway", "attempt": float64(1), "auth_ok": true, "tls": true}
					evidence := `{"mock":"nettest-agentgateway","request":{"model":"upstream-a"}}`
					switch c.Name {
					case "retry-once":
						j["attempt"] = float64(2)
					case "retry-exhausted":
						status = 503
						j["attempt"] = float64(3)
					case "retry-not-listed":
						status = 400
					case "retry-precondition-false":
						status = 503
					case "tls-untrusted-rejected":
						status = 502
					case "auth-missing", "auth-invalid":
						status = 401
					case "guard-reject":
						status = 403
						body = "NETTEST_PROMPT_DENIED"
					case "cache-auto-markers":
						evidence = `{"mock":"nettest-agentgateway","cache_system":true,"cache_history":true,"cache_last":false,"cache_tools":true}`
					case "cache-client-precedence":
						evidence = `{"cache_system":false,"cache_history":false,"cache_last":true,"cache_tools":false}`
					case "nettest-match":
						evidence = `{"request":{"model":"nettest-match"}}`
					case "nettest-transform":
						evidence = `{"request":{"model":"upstream-rewritten"}}`
					}
					j["choices"] = []any{map[string]any{"message": map[string]any{"content": evidence}}}
					j["content"] = []any{map[string]any{"text": evidence}}
					response := map[string]any{"status": int64(status), "json": j, "body": body}
					ctx := map[string]any{"error": nil, "response": response}
					for _, expr := range c.Assertions {
						ok, err := env.EvalBool(expr, ctx)
						if err != nil || !ok {
							t.Errorf("fixture rejected: %s: %v", expr, err)
						}
					}
					if strings.HasPrefix(c.Name, "affinity-") {
						results := make([]any, 8)
						for i := range results {
							results[i] = ctx
						}
						for _, expr := range c.AggregateAssertions {
							ok, err := env.EvalBool(expr, map[string]any{"results": results})
							if err != nil || !ok {
								t.Errorf("stable affinity rejected: %v", err)
							}
							mixed := map[string]any{"error": nil, "response": map[string]any{"status": int64(200), "json": map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": "upstream-b"}}}}}}
							results[7] = mixed
							ok, err = env.EvalBool(expr, map[string]any{"results": results})
							if err != nil || ok {
								t.Errorf("mixed affinity not rejected: %v", err)
							}
						}
					}
				})
			}
		}
	}
}
