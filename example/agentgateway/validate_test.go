package agentgateway

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	nettest "github.com/yylt/nettest-operator/api/v1alpha1"
	netcel "github.com/yylt/nettest-operator/internal/cel"
	"github.com/yylt/nettest-operator/internal/plan"
	"github.com/yylt/nettest-operator/internal/source"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	celvalidation "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/pruning"
	crvalidation "k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	kjson "k8s.io/apimachinery/pkg/util/json"
	"k8s.io/apimachinery/pkg/util/validation/field"
	kyaml "k8s.io/apimachinery/pkg/util/yaml"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	syaml "sigs.k8s.io/yaml"
)

var scenarios = map[string]int{"retry": 4, "tls": 2, "auth": 3, "session-affinity": 2, "ai/prompt-guard": 2, "ai/prompt-caching": 2, "model": 2}

type schema struct {
	validator  crvalidation.SchemaCreateValidator
	structural *structuralschema.Structural
}

func TestExamples(t *testing.T) {
	schemas := loadSchemas(t)
	env, err := netcel.NewEnv()
	if err != nil {
		t.Fatal(err)
	}
	for scenario, count := range scenarios {
		t.Run(scenario, func(t *testing.T) {
			cmd := exec.Command("kubectl", "kustomize", scenario)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("kustomize: %v: %s", err, output)
			}
			var target *nettest.TestTarget
			var src *nettest.HTTPSource
			for _, obj := range decode(t, output) {
				switch obj.GetKind() {
				case "TestTarget":
					validateSchema(t, schemas["TestTarget"], obj.Object)
					target = new(nettest.TestTarget)
					b, _ := json.Marshal(obj.Object)
					if err := json.Unmarshal(b, target); err != nil {
						t.Fatal(err)
					}
				case "HTTPSource":
					validateSchema(t, schemas["HTTPSource"], obj.Object)
					src = new(nettest.HTTPSource)
					b, _ := json.Marshal(obj.Object)
					if err := json.Unmarshal(b, src); err != nil {
						t.Fatal(err)
					}
				case "ConfigMap": // Kustomize's management-side script carrier.
				default:
					t.Fatalf("unexpected top-level kind %s", obj.GetKind())
				}
			}
			if target == nil || src == nil {
				t.Fatal("target/source missing")
			}
			if target.Spec.Namespace.Mode != nettest.NamespaceExisting {
				t.Fatal("must reuse route namespace")
			}
			if src.Spec.Test.TargetRef.Name != target.Name {
				t.Fatal("source target mismatch")
			}
			p, err := plan.Build(env, target.Spec.Resources)
			if err != nil {
				t.Fatal(err)
			}
			created := map[string]any{}
			for _, step := range p.Steps {
				obj := step.Object
				kind := obj["kind"].(string)
				if kind == "Gateway" || kind == "HTTPRoute" {
					t.Fatalf("must not create %s", kind)
				}
				if kind == "AgentgatewayBackend" || kind == "AgentgatewayPolicy" || kind == "AgentgatewayModel" {
					validateSchema(t, schemas[kind], obj)
					if step.Template.ReadyWhen == "" {
						t.Errorf("%s lacks readiness", step.Template.ID)
					}
				}
				if step.Template.ID == "mock-service" {
					obj["spec"].(map[string]any)["clusterIP"] = "10.96.0.10"
				}
				if step.Template.ID == "mock-pod" {
					obj["metadata"].(map[string]any)["uid"] = "synthetic-pod"
				}
				created[step.Template.ID] = obj
				for _, binding := range step.Template.Bindings {
					if _, err := env.Eval(binding.Expression, map[string]any{"resources": created}); err != nil {
						t.Errorf("%s binding: %v", step.Template.ID, err)
					}
				}
			}
			for name, out := range target.Spec.Outputs {
				if _, err := env.Eval(out.Expression, map[string]any{"resources": created}); err != nil {
					t.Errorf("output %s: %v", name, err)
				}
			}
			if len(src.Spec.Test.Cases) != count {
				t.Fatalf("cases=%d want=%d", len(src.Spec.Test.Cases), count)
			}
			cfg, err := source.BuildRunConfig(env, src, "synthetic-run", "synthetic-digest", map[string]string{"gatewayURL": "http://192.0.2.1:8080", "mockUID": "synthetic-pod"})
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range cfg.Cases {
				if c.Request.URL == "http://placeholder.invalid/" {
					t.Errorf("%s URL binding missing", c.Name)
				}
				// Every test must reject network failure, including expected policy denial.
				ok, err := env.EvalBool(c.Assertions[0], map[string]any{"error": map[string]any{"kind": "connect"}, "response": nil})
				if err != nil || ok {
					t.Errorf("%s accepts network failure: %v", c.Name, err)
				}
			}
		})
	}
}

func loadSchemas(t *testing.T) map[string]schema {
	t.Helper()
	root := filepath.Join("..", "..", "..", "agentgateway", "controller", "install", "helm", "agentgateway-crds", "files", "crds")
	paths := map[string]string{
		"AgentgatewayModel":   filepath.Join(root, "agentgateway.dev_agentgatewaymodels.yaml"),
		"AgentgatewayPolicy":  filepath.Join(root, "agentgateway.dev_agentgatewaypolicies.yaml"),
		"AgentgatewayBackend": filepath.Join(root, "agentgateway.dev_agentgatewaybackends.yaml"),
		"TestTarget":          "../../config/crd/bases/nettest.io_testtargets.yaml",
		"HTTPSource":          "../../config/crd/bases/nettest.io_httpsources.yaml",
	}
	out := map[string]schema{}
	for kind, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var crd apiextensionsv1.CustomResourceDefinition
		if err := syaml.Unmarshal(data, &crd); err != nil {
			t.Fatal(err)
		}
		var spec apiextensions.JSONSchemaProps
		if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(crd.Spec.Versions[0].Schema.OpenAPIV3Schema, &spec, nil); err != nil {
			t.Fatal(err)
		}
		validator, _, err := crvalidation.NewSchemaValidator(&spec)
		if err != nil {
			t.Fatal(err)
		}
		structural, err := structuralschema.NewStructural(&spec)
		if err != nil {
			t.Fatal(err)
		}
		out[kind] = schema{validator, structural}
	}
	return out
}

func validateSchema(t *testing.T, s schema, obj map[string]any) {
	t.Helper()
	if errs := crvalidation.ValidateCustomResource(field.NewPath("object"), obj, s.validator); len(errs) > 0 {
		t.Errorf("schema %s: %v", obj["kind"], errs)
	}
	// plan.Build decodes RawExtension with json.Number; Kubernetes CEL expects
	// the int64/float64 representation used by unstructured API objects.
	encoded, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	var normalized map[string]any
	if err := kjson.Unmarshal(encoded, &normalized); err != nil {
		t.Fatal(err)
	}
	obj = normalized
	copy := (&unstructured.Unstructured{Object: obj}).DeepCopy().Object
	unknown := pruning.PruneWithOptions(copy, s.structural, true, structuralschema.UnknownFieldPathOptions{TrackUnknownFieldPaths: true})
	if len(unknown) > 0 {
		t.Errorf("unknown fields %s: %v", obj["kind"], unknown)
	}
	validator := celvalidation.NewValidator(s.structural, true, celconfig.PerCallLimit)
	if validator != nil {
		errs, _ := validator.Validate(t.Context(), field.NewPath("object"), s.structural, obj, nil, celconfig.RuntimeCELCostBudget)
		if len(errs) > 0 {
			t.Errorf("CRD CEL %s: %v", obj["kind"], errs)
		}
	}
}

func decode(t *testing.T, raw []byte) []*unstructured.Unstructured {
	t.Helper()
	decoder := kyaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
	var out []*unstructured.Unstructured
	for {
		var obj map[string]any
		if err := decoder.Decode(&obj); err != nil {
			if err == io.EOF {
				return out
			}
			t.Fatal(err)
		}
		if len(obj) > 0 {
			out = append(out, &unstructured.Unstructured{Object: obj})
		}
	}
}
