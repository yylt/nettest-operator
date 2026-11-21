package netmatrix

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	nettestv1alpha1 "github.com/yylt/nettest-operator/api/v1alpha1"
	netcel "github.com/yylt/nettest-operator/internal/cel"
	"github.com/yylt/nettest-operator/internal/plan"
	"github.com/yylt/nettest-operator/internal/protocol"
	"github.com/yylt/nettest-operator/internal/source"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	crvalidation "k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation/field"
	kyaml "k8s.io/apimachinery/pkg/util/yaml"
	syaml "sigs.k8s.io/yaml"
)

func TestNetMatrixOverlays(t *testing.T) {
	env, err := netcel.NewEnv()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join("..", "..")
	schemas := loadMatrixSchemas(t, root)
	counts := map[string]int{"cluster": 32, "local": 32, "vip": 36, "fip": 38}
	var baseTarget *nettestv1alpha1.TestTarget
	var baseSources map[string]*nettestv1alpha1.HTTPSource

	for _, overlay := range []string{"cluster", "local", "vip", "fip"} {
		wantCount := counts[overlay]
		t.Run(overlay, func(t *testing.T) {
			cmd := exec.Command("kubectl", "kustomize", filepath.Join("overlays", overlay))
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			output, err := cmd.Output()
			if err != nil {
				t.Fatalf("kubectl kustomize: %v: %s", err, stderr.String())
			}
			objects := decodeDocuments(t, output)
			target := new(nettestv1alpha1.TestTarget)
			sources := map[string]*nettestv1alpha1.HTTPSource{}
			for _, object := range objects {
				switch object.GetKind() {
				case "TestTarget":
					if err := runtimeDecode(object, target); err != nil {
						t.Fatal(err)
					}
				case "HTTPSource":
					src := new(nettestv1alpha1.HTTPSource)
					if err := runtimeDecode(object, src); err != nil {
						t.Fatal(err)
					}
					sources[src.Name] = src
				}
				if object.GetKind() == "TestTarget" || object.GetKind() == "HTTPSource" {
					validateMatrixSchema(t, schemas[object.GetKind()], object.Object)
				}
			}
			if target.Name == "" {
				t.Fatal("rendered TestTarget missing")
			}
			caseTotal := 0
			for _, src := range sources {
				if len(src.Spec.Test.Cases) > 50 {
					t.Errorf("source %s has %d cases", src.Name, len(src.Spec.Test.Cases))
				}
				caseTotal += len(src.Spec.Test.Cases)
				cfg, err := source.BuildRunConfig(env, src, "synthetic-run", "synthetic-digest", syntheticOutputs())
				if err != nil {
					t.Errorf("BuildRunConfig(%s): %v", src.Name, err)
				}
				for _, c := range src.Spec.Test.Cases {
					denied := overlay == "local" && src.Name == "net-matrix-external" && strings.HasPrefix(c.Name, "N07")
					mode := "p"
					if strings.HasSuffix(c.Name, "-H") {
						mode = "h"
					}
					for _, failure := range []bool{false, true} {
						ctx := map[string]any{"error": nil, "response": map[string]any{"status": int64(200), "json": map[string]any{"pod": "matrix-" + mode, "node": "replace-node-a", "host_network": mode == "h", "source_ip": "192.0.2.30", "request_id": c.Name}}}
						if failure {
							ctx["error"] = map[string]any{"kind": "connect"}
							ctx["response"] = nil
						}
						for _, expr := range c.Assertions {
							ok, err := env.EvalBool(expr, ctx)
							if err != nil {
								t.Errorf("%s/%s failure=%v: %v", src.Name, c.Name, failure, err)
							}
							if failure && !denied && ok {
								t.Errorf("positive case accepted failed request: %s", c.Name)
							}
							if failure && denied && !ok {
								t.Errorf("Local deny rejected connection error: %s", c.Name)
							}
							if !failure && !denied && !ok {
								t.Errorf("positive response rejected: %s: %s", c.Name, expr)
							}
						}
					}
					for _, expr := range c.Assertions {
						if err := env.Compile(expr); err != nil {
							t.Errorf("%s/%s assertion: %v", src.Name, c.Name, err)
						}
						if strings.Contains(expr, "request.") || strings.Contains(expr, "target.") {
							t.Errorf("assertion must not access request/target: %s", expr)
						}
					}
				}
				if err == nil {
					validateBindings(t, src, cfg, syntheticOutputs())
				}
			}
			if caseTotal != wantCount {
				t.Errorf("case total = %d, want %d", caseTotal, wantCount)
			}
			p, err := plan.Build(env, target.Spec.Resources)
			if err != nil {
				t.Fatalf("plan.Build: %v", err)
			}
			assertDAG(t, target.Spec.Resources, p)
			for name, output := range target.Spec.Outputs {
				if err := env.Compile(output.Expression); err != nil {
					t.Errorf("output %s: %v", name, err)
				}
			}
			if overlay == "cluster" {
				baseTarget, baseSources = target, sources
			}
			if overlay == "local" && baseTarget != nil {
				assertLocalOnlyChanges(t, baseTarget, baseSources, target, sources)
			}
		})
	}

}

func loadMatrixSchemas(t *testing.T, root string) map[string]crvalidation.SchemaCreateValidator {
	t.Helper()
	out := map[string]crvalidation.SchemaCreateValidator{}
	for kind, file := range map[string]string{"TestTarget": "nettest.io_testtargets.yaml", "HTTPSource": "nettest.io_httpsources.yaml"} {
		b, err := os.ReadFile(filepath.Join(root, "config", "crd", "bases", file))
		if err != nil {
			t.Fatal(err)
		}
		var crd apiextensionsv1.CustomResourceDefinition
		if err := syaml.Unmarshal(b, &crd); err != nil {
			t.Fatal(err)
		}
		var schema apiextensions.JSONSchemaProps
		if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(crd.Spec.Versions[0].Schema.OpenAPIV3Schema, &schema, nil); err != nil {
			t.Fatal(err)
		}
		validator, _, err := crvalidation.NewSchemaValidator(&schema)
		if err != nil {
			t.Fatalf("schema %s: %v", kind, err)
		}
		out[kind] = validator
	}
	return out
}

func decodeDocuments(t *testing.T, raw []byte) []*unstructured.Unstructured {
	t.Helper()
	decoder := kyaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
	var out []*unstructured.Unstructured
	for {
		var object map[string]any
		if err := decoder.Decode(&object); err != nil {
			if err == io.EOF {
				break
			}
			t.Fatal(err)
		}
		if len(object) == 0 {
			continue
		}
		out = append(out, &unstructured.Unstructured{Object: object})
	}
	return out
}

func runtimeDecode(in *unstructured.Unstructured, out any) error {
	b, err := json.Marshal(in.Object)
	if err != nil {
		return err
	}
	return syaml.Unmarshal(b, out)
}

func validateMatrixSchema(t *testing.T, validator crvalidation.SchemaCreateValidator, object map[string]any) {
	t.Helper()
	if errs := crvalidation.ValidateCustomResource(field.NewPath("object"), object, validator); len(errs) > 0 {
		t.Fatalf("CRD schema validation: %v", errs)
	}
}

func syntheticOutputs() map[string]string {
	return map[string]string{"pIP": "10.0.0.21", "pPort": "18080", "pClusterIP": "10.96.0.21", "pNodePort": "31080", "pDNS": "matrix-p.net-matrix-target.svc", "hIP": "10.0.0.22", "hPort": "18081", "hClusterIP": "10.96.0.22", "hNodePort": "31081", "hDNS": "matrix-h.net-matrix-target.svc", "nodeA": "replace-node-a", "nodeB": "replace-node-b", "nodeAIP": "192.0.2.10", "nodeBIP": "192.0.2.11", "vip": "192.0.2.20", "fip": "198.51.100.20"}
}

func validateBindings(t *testing.T, src *nettestv1alpha1.HTTPSource, cfg *protocol.RunConfig, outputs map[string]string) {
	t.Helper()
	if len(cfg.Cases) != len(src.Spec.Test.Cases) {
		t.Fatalf("%s: config cases mismatch", src.Name)
	}
	for i, c := range src.Spec.Test.Cases {
		for _, b := range c.Request.Bindings {
			got, err := netcel.NewEnv()
			if err != nil {
				t.Fatal(err)
			}
			value, err := got.Eval(b.Expression, map[string]any{"target": map[string]any{"outputs": outputs}, "outputs": outputs})
			if err != nil {
				t.Fatalf("%s/%s binding: %v", src.Name, c.Name, err)
			}
			if b.Path == "/url" && !strings.Contains(cfg.Cases[i].Request.URL, fmt.Sprint(value)) {
				t.Fatalf("%s/%s binding value %v not reflected in URL %q", src.Name, c.Name, value, cfg.Cases[i].Request.URL)
			}
		}
	}
}

func assertDAG(t *testing.T, resources []nettestv1alpha1.ResourceTemplate, p *plan.Plan) {
	t.Helper()
	pos := map[string]int{}
	for i, step := range p.Steps {
		pos[step.Template.ID] = i
	}
	if len(pos) != len(resources) {
		t.Fatalf("DAG has %d steps for %d resources", len(pos), len(resources))
	}
	for _, resource := range resources {
		for _, dep := range resource.DependsOn {
			if pos[dep] >= pos[resource.ID] {
				t.Errorf("%s appears before dependency %s", resource.ID, dep)
			}
		}
	}
}

func assertLocalOnlyChanges(t *testing.T, base *nettestv1alpha1.TestTarget, baseSources map[string]*nettestv1alpha1.HTTPSource, local *nettestv1alpha1.TestTarget, localSources map[string]*nettestv1alpha1.HTTPSource) {
	t.Helper()
	if len(base.Spec.Resources) != len(local.Spec.Resources) {
		t.Fatal("Local changed target resource count")
	}
	for i := range base.Spec.Resources {
		before, after := base.Spec.Resources[i], local.Spec.Resources[i]
		if before.ID != after.ID {
			t.Fatalf("Local changed resource order/id at %d", i)
		}
		if before.ID == "service-p" || before.ID == "service-h" {
			var b, a map[string]any
			_ = json.Unmarshal(before.Manifest.Raw, &b)
			_ = json.Unmarshal(after.Manifest.Raw, &a)
			bs, _ := b["spec"].(map[string]any)
			as, _ := a["spec"].(map[string]any)
			beforePolicy, afterPolicy := bs["externalTrafficPolicy"], as["externalTrafficPolicy"]
			delete(bs, "externalTrafficPolicy")
			delete(as, "externalTrafficPolicy")
			if !reflect.DeepEqual(b, a) || beforePolicy != "Cluster" || afterPolicy != "Local" {
				t.Errorf("Local unexpected manifest delta for %s", before.ID)
			}
		} else if !bytes.Equal(before.Manifest.Raw, after.Manifest.Raw) {
			t.Errorf("Local changed non-Service resource %s", before.ID)
		}
	}
	for name, baseSrc := range baseSources {
		localSrc := localSources[name]
		if localSrc == nil {
			t.Errorf("Local dropped source %s", name)
			continue
		}
		if name != "net-matrix-external" {
			if !reflect.DeepEqual(baseSrc.Spec.Test.Cases, localSrc.Spec.Test.Cases) {
				t.Errorf("Local changed cases for %s", name)
			}
			continue
		}
		for i := range baseSrc.Spec.Test.Cases {
			before, after := baseSrc.Spec.Test.Cases[i], localSrc.Spec.Test.Cases[i]
			if before.Name != after.Name {
				t.Errorf("Local changed case order/name at %d", i)
				continue
			}
			if !strings.HasPrefix(after.Name, "N07") {
				if !reflect.DeepEqual(before, after) {
					t.Errorf("Local changed non-N07 case %s", before.Name)
				}
				continue
			}
			if len(after.Assertions) != 2 || after.Assertions[0] != "error != null" || !strings.Contains(after.Assertions[1], "response.json.node == 'replace-node-a'") {
				t.Errorf("Local %s should assert error and the replaced node name: %v", after.Name, after.Assertions)
			}
			before.Assertions = after.Assertions
			if !reflect.DeepEqual(before, after) {
				t.Errorf("Local changed N07 request beyond assertions for %s", before.Name)
			}
		}
	}
}
