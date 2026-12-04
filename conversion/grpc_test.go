package conversion

import (
	"strings"
	"testing"

	networking_v1 "k8s.io/api/networking/v1"
	"k8s.io/utils/ptr"
	gatewayapi_v1 "sigs.k8s.io/gateway-api/apis/v1"
)

const testGreeterService = "hello.v1.Greeter"

func TestGRPCPathMatch(t *testing.T) {
	for _, tc := range []struct {
		name, path, service, method string
		pathType                    networking_v1.PathType
		valid                       bool
	}{
		{"all", "/", "", "", networking_v1.PathTypePrefix, true},
		{"service", "/hello.v1.Greeter", testGreeterService, "", networking_v1.PathTypePrefix, true},
		{"service slash", "/hello.v1.Greeter/", testGreeterService, "", networking_v1.PathTypePrefix, true},
		{"method", "/hello.v1.Greeter/SayHello", testGreeterService, "SayHello", networking_v1.PathTypeExact, true},
		{"exact root", "/", "", "", networking_v1.PathTypeExact, false},
		{"exact service", "/hello.v1.Greeter", "", "", networking_v1.PathTypeExact, false},
		{"method prefix", "/hello.v1.Greeter/Say", testGreeterService, "Say", networking_v1.PathTypePrefix, true},
		{"method prefix slash", "/hello.v1.Greeter/Say/", testGreeterService, "Say", networking_v1.PathTypePrefix, true},
		{"nested prefix", "/hello.v1.Greeter/Say/more", "", "", networking_v1.PathTypePrefix, false},
		{"implementation specific", "/hello.v1.Greeter/SayHello", "", "", networking_v1.PathTypeImplementationSpecific, false},
		{"regex", "/hello.v1.Greeter/.*", "", "", networking_v1.PathTypeExact, false},
		{"empty segment", "/hello..Greeter/Hello", "", "", networking_v1.PathTypeExact, false},
		{"extra segment", "/hello.Greeter/Hello/more", "", "", networking_v1.PathTypeExact, false},
		{"query", "/hello.Greeter/Hello?x=1", "", "", networking_v1.PathTypeExact, false},
		{"encoded", "/hello.Greeter/%48ello", "", "", networking_v1.PathTypeExact, false},
		{"no slash", "hello.Greeter/Hello", "", "", networking_v1.PathTypeExact, false},
		{"unknown path type", "/", "", "", networking_v1.PathType("unknown"), false},
		{"service exceeds schema length", "/" + strings.Repeat("a", 1025), "", "", networking_v1.PathTypePrefix, false},
		{"method exceeds schema length", "/Greeter/" + strings.Repeat("a", 1025), "", "", networking_v1.PathTypeExact, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			match, err := grpcPathMatch(networking_v1.HTTPIngressPath{Path: tc.path, PathType: &tc.pathType})
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, error=%v", tc.valid, err)
			}
			if !tc.valid {
				return
			}
			if tc.service == "" {
				if match.Method != nil {
					t.Fatalf("catch-all should have no method constraint: %#v", match)
				}
				return
			}
			if match.Method == nil || ptr.Deref(match.Method.Service, "") != tc.service ||
				ptr.Deref(match.Method.Method, "") != tc.method ||
				ptr.Deref(match.Method.Type, "") != gatewayapi_v1.GRPCMethodMatchExact {
				t.Fatalf("unexpected match: %#v", match.Method)
			}
		})
	}
	if _, err := grpcPathMatch(networking_v1.HTTPIngressPath{Path: "/"}); err == nil {
		t.Fatal("missing pathType must not broaden to catch-all")
	}
}
