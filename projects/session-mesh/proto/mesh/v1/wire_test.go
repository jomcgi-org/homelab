package meshv1_test

import (
	"os"
	"regexp"
	"testing"

	meshv1 "github.com/jomcgi-org/ate-mesh/proto/mesh/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
	"gopkg.in/yaml.v3"
)

func TestHTTPMappings(t *testing.T) {
	file, err := os.Open("http_mappings.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var service struct {
		Type          string
		ConfigVersion int `yaml:"config_version"`
		HTTP          struct {
			Rules []struct{ Selector, Post, Body string }
		}
	}
	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	if err := decoder.Decode(&service); err != nil {
		t.Fatal(err)
	}
	if service.Type != "google.api.Service" || service.ConfigVersion != 3 {
		t.Fatal("expected a google.api.Service v3 configuration")
	}

	missing := make(map[string]bool)
	for name, file := range map[protoreflect.Name]protoreflect.FileDescriptor{
		"RuntimeService":     meshv1.File_mesh_v1_runtime_proto,
		"ProvisionerService": meshv1.File_mesh_v1_provisioner_proto,
		"MeterService":       meshv1.File_mesh_v1_meter_proto,
	} {
		descriptor := file.Services().ByName(name)
		if descriptor == nil {
			t.Fatalf("missing service %s", name)
		}
		methods := descriptor.Methods()
		for i := 0; i < methods.Len(); i++ {
			missing[string(methods.Get(i).FullName())] = true
		}
	}

	// Keep credentials, identifiers and structured input in the JSON body.
	path := regexp.MustCompile(`^/v1/[a-z][a-z0-9-]*:[a-z][A-Za-z0-9]*$`)
	routes := make(map[string]string)
	for _, rule := range service.HTTP.Rules {
		if !missing[rule.Selector] {
			t.Errorf("unknown or duplicate selector %q", rule.Selector)
		}
		delete(missing, rule.Selector)
		if !path.MatchString(rule.Post) || rule.Body != "*" {
			t.Errorf("invalid POST mapping for %s: %+v", rule.Selector, rule)
		}
		if previous, ok := routes[rule.Post]; ok {
			t.Errorf("%s and %s share POST %s", previous, rule.Selector, rule.Post)
		}
		routes[rule.Post] = rule.Selector
	}
	for selector := range missing {
		t.Errorf("missing mapping for %s", selector)
	}
}
