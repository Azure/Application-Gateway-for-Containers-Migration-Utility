# Application Gateway for Containers Migration Utility

A CLI utility for migrating Kubernetes Ingress resources from **Application Gateway Ingress Controller (AGIC)** or **NGINX Ingress Controller** to **Azure Application Gateway for Containers** using Gateway API.

## Overview

The Application Gateway for Containers Migration Utility automates the translation of ingress annotations and routing rules into Gateway API resources compatible with [Azure Application Gateway for Containers](https://aka.ms/agc). It supports:

- **AGIC** (Application Gateway Ingress Controller) annotations
- **NGINX Ingress Controller** annotations
- Detailed migration reports with actionable recommendations
- Individual or consolidated Gateway API translation ready for deployment

## Prerequisites

- Go 1.26 or later
- Access to a Kubernetes cluster (for cluster mode) or YAML manifests (for files mode)

## Deployment Modes

Application Gateway for Containers supports two deployment strategies:

### Bring Your Own (BYO) Deployment

In BYO mode, you create the AGC resources in Azure first (via Portal, CLI, Terraform, etc.), then reference the resource ID when running the migration utility. Use `--byo-resource-id` to specify the existing AGC resource.

```bash
./agc-migration files --byo-resource-id "/subscriptions/.../applicationGateways/my-agc" ./manifests/*.yaml
```

See [Create Application Gateway for Containers - bring your own deployment](https://learn.microsoft.com/azure/application-gateway/for-containers/quickstart-create-application-gateway-for-containers-byo-deployment) for setup instructions.

### Managed by ALB Controller

In managed mode, the migration utility generates an `ApplicationLoadBalancer` custom resource that the ALB Controller uses to automatically create and manage the AGC resources in Azure. Use `--managed-subnet-id` to specify the delegated subnet.

```bash
./agc-migration cluster --managed-subnet-id "/subscriptions/.../subnets/agc-subnet"
```


See [Create Application Gateway for Containers managed by ALB Controller](https://learn.microsoft.com/azure/application-gateway/for-containers/quickstart-create-application-gateway-for-containers-managed-by-alb-controller) for setup instructions.

## Building the Utility

### Build for all platforms

```bash
./build.sh
```

This creates binaries in the `bin/` directory for:
- Linux (amd64, arm64)
- macOS (amd64, arm64)
- Windows (amd64, arm64)

## Running the Utility

The migration utility reads ingress resources and generates Gateway API YAML configurations that you can review and apply when ready.

> **Note:** This utility does **not** modify any existing resources on a live cluster.

### Migrate from YAML Files

Converts ingress YAML files into Gateway API resources:

```bash
# AGIC ingresses (default provider)
./agc-migration files --byo-resource-id "$AGC_ID" ./manifests/*.yaml

# NGINX ingresses
./agc-migration files --provider nginx --ingress-class nginx --managed-subnet-id "$SUBNET_ID" ./manifests/*.yaml

# Output to a file instead of stdout
./agc-migration files --byo-resource-id "$AGC_ID" --output-file converted.yaml ./manifests/*.yaml

# Output to a directory (one file per resource)
./agc-migration files --byo-resource-id "$AGC_ID" --output-dir ./output ./manifests/*.yaml
```

If you have Go installed you can run it directly without building first:
```bash
# AGIC ingresses (default provider)
go run ./cmd agc-migration files --byo-resource-id "$AGC_ID" ./manifests/*.yaml
```

### Migrate from a Live Cluster

Reads ingresses from your cluster and generates Gateway API resources. This is a **read-only operation** and does not modify or delete any existing ingresses or affect your production workloads.

```bash
# AGIC ingresses (default)
./agc-migration cluster --byo-resource-id "$AGC_ID"

# NGINX ingresses
./agc-migration cluster --provider nginx --ingress-class nginx --managed-subnet-id "$SUBNET_ID"

# Specify a kubeconfig context
./agc-migration cluster --context my-cluster --byo-resource-id "$AGC_ID"
```

### CLI Options

| Option | Description |
|--------|-------------|
| `--byo-resource-id`, `-b` | Azure resource ID of a BYO Application Gateway for Containers |
| `--byo-frontend-name` | Existing BYO frontend name; required for private BYO migrations |
| `--frontend` | Frontend exposure: `auto` (default), `public` (`azure-alb-external`), or `private` (`azure-alb-internal`) |
| `--managed-subnet-id`, `-m` | Azure resource ID of a delegated subnet for managed AGC |
| `--provider`, `-p` | Ingress controller type: `agic` (default) or `nginx` |
| `--ingress-class`, `-c` | IngressClass name to filter by (default: `azure/application-gateway`) |
| `--output-dir`, `-o` | Directory to write converted YAML files (one file per resource) |
| `--output-file` | Single file to write all converted YAML |
| `--dry-run` | Run migration without generating output files |
| `--waf-id`, `-w` | WAF policy ID to use in AGC |
| `--context` | Kubernetes context to use (cluster mode only; defaults to current kubeconfig context) |

## Migration Notes

### Named backend ports

For both AGIC and NGINX, named Ingress backend ports resolve to the referenced Service's numeric `spec.ports[].port`, not `targetPort`.

- **File mode:** Ensure you include the referenced Service manifests so port names can be resolved.
- Missing Services, unknown port names, and Service lookup failures are reported as Ingress issues; affected paths are not migrated.

### Redirects

AGC redirects support **301, 302, 303, 307 and 308**. NGINX redirect URL/code pairs migrate together, independent of annotation order. A temporal redirect takes precedence over a permanent redirect. Code-only annotations do not create redirects. Codes outside NGINX's accepted range (temporal: 300-307, permanent: 300-308) migrate as the NGINX default (302 temporal, 301 permanent) with a warning; for example, `temporal-redirect-code: "308"` produces a 302 redirect. Codes 300, 304, 305 and 306 and non-integer codes are reported unsupported.

Redirect-only rules contain no backend references. Temporal redirect URLs must use `http` or `https`; permanent redirect URLs can also be relative paths. URLs with variables, user information, explicit query strings or fragments, IP address hosts, and invalid ports are reported unsupported rather than silently changing the destination.

URL redirects take precedence over `rewrite-target`, `upstream-vhost`, and `backend-protocol`; these settings produce a dedicated warning and no URLRewrite filter or BackendTLSPolicy. Because `rewrite-target` makes NGINX match paths as regular expressions, the redirect rules use RegularExpression path matches. An `app-root` redirect remains a separate exact `/` rule, while the URL redirect applies to the other rules.

`from-to-www-redirect` generates a separate HTTPRoute for the alias host (`www.example.com` for `example.com`, and the reverse) that redirects to the Ingress host with **308**, preserving scheme, path and query. The alias route uses the same listener type as the Ingress host; with TLS, an HTTPS listener for the alias reuses the host's certificate, which must also cover the alias. No alias route is generated when an Ingress already defines the alias host or the host is a wildcard.

Gateway API preserves incoming query strings, unlike static NGINX redirect URLs that can discard them. Migrated URL redirects include a warning to verify query behavior.

HTTPS redirects explicitly use **301 for AGIC** and **308 for NGINX**. Custom NGINX controller ConfigMap redirect codes are not collected.

### Private frontends

`--frontend auto` selects `azure-alb-internal` for private ingress and `azure-alb-external` for public ingress. Use `--frontend public` or `--frontend private` to override inference.

- **AGIC:** `use-private-ip: "true"` or the cluster's `USE_PRIVATE_IP=true` selects private ingress. Files mode cannot determine the controller's `USE_PRIVATE_IP`; when an annotation does not establish private exposure, the utility selects public and records a warning. Set `--frontend` explicitly to avoid that assumption.
- **NGINX:** Exposure is inferred from the application routing add-on's `NginxIngressController.spec.loadBalancerAnnotations`, or from ingress-nginx controller Deployments/DaemonSets and matching LoadBalancer Services. The annotation `service.beta.kubernetes.io/azure-load-balancer-internal: "true"` selects private ingress; private status IPs alone do not.
- **NGINX files mode:** Include the `NginxIngressController`, or the ingress-nginx Deployment/DaemonSet, IngressClass, and Service manifests needed for inference.
- Missing, ambiguous, or incomplete NGINX controller discovery falls back to public and records an Ingress issue in the report. An explicit public override of AGIC `USE_PRIVATE_IP=true` is also reported.
- Invalid controller exposure settings or mixed public/private Ingresses fail automatic migration. Each run produces one Gateway. Separate runs reuse Gateway, HTTPRoute, and policy names: rename conflicting resources and update all references before applying both outputs. `--frontend private` selects private exposure; it does not create a separately named Gateway.
- Private BYO migrations require `--byo-frontend-name` identifying an existing private frontend. For managed deployments, ALB Controller provisions the frontend. Private endpoints must be created and approved separately. See [Configure private ingress with Gateway API](https://learn.microsoft.com/azure/application-gateway/for-containers/how-to-private-ingress-gateway-api).

## Running Tests

### Run all tests

```bash
go test ./... -v
```

### Run provider unit tests only

```bash
# AGIC provider tests
go test ./conversion/providers/agic/... -v

# NGINX provider tests
go test ./conversion/providers/nginx/... -v
```

### Run E2E tests

```bash
go test ./e2e/... -v
```

### Run tests with coverage

```bash
./coverage.sh
```

## Supported Annotations

### AGIC Annotations

The following Application Gateway Ingress Controller annotations are supported for migration:

| Annotation | Description | AGC Resource |
|------------|-------------|--------------|
| `appgw.ingress.kubernetes.io/request-timeout` | Request timeout in seconds (1-86400) | HTTPRoute rules[].timeouts.request |
| `appgw.ingress.kubernetes.io/use-private-ip` | Select a private frontend | Gateway gatewayClassName |
| `appgw.ingress.kubernetes.io/cookie-based-affinity` | Enable session affinity | RoutePolicy |
| `appgw.ingress.kubernetes.io/backend-hostname` | Backend hostname rewrite | HTTPRoute URLRewrite |
| `appgw.ingress.kubernetes.io/backend-path-prefix` | Backend path prefix rewrite | HTTPRoute URLRewrite |
| `appgw.ingress.kubernetes.io/backend-protocol` | Backend protocol (HTTP/HTTPS) | BackendTLSPolicy |
| `appgw.ingress.kubernetes.io/ssl-redirect` | Redirect HTTP to HTTPS | HTTPRoute (redirect) |
| `appgw.ingress.kubernetes.io/appgw-ssl-profile` | Frontend TLS profile | FrontendTLSPolicy |
| `appgw.ingress.kubernetes.io/appgw-trusted-root-certificate` | Backend trusted CA | BackendTLSPolicy |
| `appgw.ingress.kubernetes.io/hostname-extension` | Additional hostnames | HTTPRoute hostnames |
| `appgw.ingress.kubernetes.io/health-probe-hostname` | Health probe hostname | HealthCheckPolicy |
| `appgw.ingress.kubernetes.io/health-probe-path` | Health probe path | HealthCheckPolicy |
| `appgw.ingress.kubernetes.io/health-probe-port` | Health probe port | HealthCheckPolicy |
| `appgw.ingress.kubernetes.io/health-probe-interval` | Health probe interval | HealthCheckPolicy |
| `appgw.ingress.kubernetes.io/health-probe-timeout` | Health probe timeout | HealthCheckPolicy |
| `appgw.ingress.kubernetes.io/health-probe-unhealthy-threshold` | Unhealthy threshold | HealthCheckPolicy |
| `appgw.ingress.kubernetes.io/health-probe-status-codes` | Expected status codes | HealthCheckPolicy |
| `appgw.ingress.kubernetes.io/waf-policy-for-path` | WAF policy ID | WAFPolicy |
| `appgw.ingress.kubernetes.io/rewrite-rule-set-custom-resource` | Custom rewrite rules | HTTPRoute filters |

### NGINX Annotations

The following NGINX Ingress Controller annotations are supported for migration:

| Annotation | Description | AGC Resource |
|------------|-------------|--------------|
| `nginx.ingress.kubernetes.io/rewrite-target` | URL rewrite target; prefix rewrites retain PathPrefix matching when combined with `use-regex` and don't apply to `app-root` redirect rules | HTTPRoute URLRewrite |
| `nginx.ingress.kubernetes.io/app-root` | Redirect from / to app root | HTTPRoute (redirect rule) |
| `nginx.ingress.kubernetes.io/use-regex` | Treat paths as regex | HTTPRoute path match |
| `nginx.ingress.kubernetes.io/x-forwarded-prefix` | Add X-Forwarded-Prefix header | HTTPRoute RequestHeaderModifier |
| `nginx.ingress.kubernetes.io/affinity` | Enable cookie session affinity | RoutePolicy |
| `nginx.ingress.kubernetes.io/session-cookie-expires` | Cookie expiration | RoutePolicy |
| `nginx.ingress.kubernetes.io/session-cookie-max-age` | Cookie max age | RoutePolicy |
| `nginx.ingress.kubernetes.io/ssl-redirect` | Redirect HTTP to HTTPS | HTTPRoute (redirect) |
| `nginx.ingress.kubernetes.io/force-ssl-redirect` | Force HTTPS redirect | HTTPRoute (redirect) |
| `nginx.ingress.kubernetes.io/backend-protocol` | Backend protocol (HTTP/HTTPS/GRPC/GRPCS) | HTTPRoute or GRPCRoute; BackendTLSPolicy for HTTPS/GRPCS |
| `nginx.ingress.kubernetes.io/upstream-vhost` | Custom Host header to backend | HTTPRoute URLRewrite |
| `nginx.ingress.kubernetes.io/permanent-redirect` | Redirect to URL (default 301) | HTTPRoute RequestRedirect |
| `nginx.ingress.kubernetes.io/permanent-redirect-code` | 301, 302, 303, 307 or 308 | HTTPRoute RequestRedirect |
| `nginx.ingress.kubernetes.io/temporal-redirect` | Redirect to URL (default 302) | HTTPRoute RequestRedirect |
| `nginx.ingress.kubernetes.io/temporal-redirect-code` | 301, 302, 303 or 307 | HTTPRoute RequestRedirect |
| `nginx.ingress.kubernetes.io/from-to-www-redirect` | Redirect between the host and its www alias | Separate HTTPRoute with RequestRedirect |
| `nginx.ingress.kubernetes.io/enable-modsecurity` | Enable WAF | WAFPolicy |
| `nginx.ingress.kubernetes.io/enable-owasp-core-rules` | Enable OWASP rules | WAFPolicy |
| `nginx.ingress.kubernetes.io/modsecurity-transaction-id` | Request tracking ID | Informational (AGC uses trackingId) |
| `nginx.ingress.kubernetes.io/server-alias` | Additional server hostnames | HTTPRoute hostnames |
| `nginx.ingress.kubernetes.io/auth-tls-secret` | mTLS CA certificate secret | FrontendTLSPolicy |
| `nginx.ingress.kubernetes.io/auth-tls-verify-client` | Client cert verification mode | FrontendTLSPolicy |
| `nginx.ingress.kubernetes.io/proxy-read-timeout` | Maps backend read-idle timeout to whole-request timeout with a migration warning (max 359999999 seconds) | HTTPRoute rules[].timeouts.request |
| `nginx.ingress.kubernetes.io/load-balance` | Load balancing algorithm | (round_robin is default) |
| `nginx.ingress.kubernetes.io/canary` | Enable canary deployment | HTTPRoute |
| `nginx.ingress.kubernetes.io/canary-weight` | Canary traffic percentage | HTTPBackendRef.Weight |
| `nginx.ingress.kubernetes.io/canary-weight-total` | Custom weight total (default 100) | Processed with canary-weight |
| `nginx.ingress.kubernetes.io/canary-by-header` | Route by header presence | HTTPHeaderMatch |
| `nginx.ingress.kubernetes.io/canary-by-header-value` | Route by exact header value | HTTPHeaderMatch (Exact) |
| `nginx.ingress.kubernetes.io/canary-by-header-pattern` | Route by header regex pattern | HTTPHeaderMatch (Regex) |
| `nginx.ingress.kubernetes.io/enable-cors` | Enable CORS (default false) | HTTPRoute CORS filter on every rule |
| `nginx.ingress.kubernetes.io/cors-allow-origin` | Comma-separated HTTP(S) origins or `*` | CORS allowOrigins |
| `nginx.ingress.kubernetes.io/cors-allow-methods` | Comma-separated RFC 9110 methods | CORS allowMethods |
| `nginx.ingress.kubernetes.io/cors-allow-headers` | Comma-separated request header names | CORS allowHeaders |
| `nginx.ingress.kubernetes.io/cors-expose-headers` | Comma-separated exposed header names | CORS exposeHeaders |
| `nginx.ingress.kubernetes.io/cors-allow-credentials` | Allow credentials (default true) | CORS allowCredentials |
| `nginx.ingress.kubernetes.io/cors-max-age` | Preflight cache lifetime in seconds | CORS maxAge |
| `nginx.ingress.kubernetes.io/mirror-target` | Safely resolvable HTTP mirror destination | HTTPRoute RequestMirror |
| `nginx.ingress.kubernetes.io/mirror-host` | Mirror Host compatibility check | Processed with mirror-target |
| `nginx.ingress.kubernetes.io/mirror-request-body` | Mirror body compatibility check (`off` unsupported) | Processed with mirror-target |

#### CORS migration

CORS settings are ignored unless `enable-cors` is true. NGINX defaults are preserved:
origin `*`, credentials `true`, methods `GET, PUT, POST, DELETE, PATCH, OPTIONS`,
headers `DNT,Keep-Alive,User-Agent,X-Requested-With,If-Modified-Since,Cache-Control,Content-Type,Range,Authorization`,
no exposed headers, and max age `1728000` seconds. When the only allowed origin is `*` and
credentials are enabled, the CORS filter sets `allowCredentials: false` and a warning is reported,
so credentialed cross-origin requests are not allowed; list explicit origins to allow credentials.
A warning notes that AGC wildcard matching covers HTTP(S), not NGINX's opaque/custom-scheme origins.
On a canary Ingress (`canary: "true"`), CORS annotations are ignored with a warning and the canary
HTTPRoute gets no CORS filter; manually apply the main Ingress's CORS filter to the canary HTTPRoute.
A canary Ingress without CORS annotations also gets a warning naming any main Ingress with the same
host and path that enables CORS, because its HTTPRoute lacks that main Ingress's CORS filter.

Active invalid or unrepresentable settings produce errors and **no CORS filter**;
review the migration report before deploying an incomplete route. Rejected settings include
`null`/custom-scheme origins, subdomain wildcards (AGC's multi-label matching would broaden
NGINX's single-label access), paths/user info in origins, unsupported methods,
wildcard methods/request headers, mixed wildcard lists, and zero/negative/overflowing
max ages. AGC requires max age `1`–`2147483647`, at most 64 origins/headers and 9 methods.
Invalid values are not silently replaced with potentially more permissive NGINX fallback defaults.
AGIC has no native CORS annotations; this support is NGINX-only.
See [AGC CORS behavior and prerequisites](https://aka.ms/agc/cors/configure).

#### Request mirroring migration

`RequestMirror` copies every request's original path, query, and body without changing primary backends. No equivalent AGIC annotations exist.
See the [input fixture](migration/testdata/request-mirroring.yaml):

```yaml
nginx.ingress.kubernetes.io/mirror-target: http://shadow.demo.svc.cluster.local:8080$request_uri
nginx.ingress.kubernetes.io/mirror-host: $http_host-shadow
nginx.ingress.kubernetes.io/mirror-request-body: "on" # also the default
```

- Targets must use HTTP and end in exactly `$request_uri`, without other paths, queries, or variables.
- Use same-namespace `service.namespace.svc.cluster.local` targets, with an optional trailing dot. Shorter names are unsupported: NGINX runtime DNS ignores search domains, and two-label names can also identify external hosts.
- Supply the existing Service or a matching numeric input Ingress backend reference. Cluster mode lists Services in mirrored namespaces; if listing fails (for example, Forbidden), those mirrors appear under `failed` and the rest of the migration continues.
- URL ports must be numeric (default 80) and identify the **Service port**, not `targetPort`; named Service/target ports are supported through that numeric port. No Services or ReferenceGrants are fabricated.
- Host must explicitly be `$http_host-shadow`; default/custom Hosts and `$http_host` alone are unsupported. Only the exact body value `off` disables copying and is unsupported; all other values mean `on`, matching ingress-nginx.
- HTTPS, external/ExternalName and cross-namespace targets, incompatible backend protocols, and request rewrite, redirect (including `*-redirect-code`), header, `app-root`, and snippet annotations (even with empty values) are unsupported.
- Mirror annotations on canary Ingresses are ignored and reported as warnings. Main-Ingress mirroring with a canary sharing a host, path, and path type (including across namespaces) is unsupported; no mirror filters are emitted.
- Unsupported groups emit no mirror filter and appear under `unsupported`; invalid URLs, unresolved Services/ports, and options without `mirror-target` appear under `failed`.
- Mirroring is all-or-nothing per Ingress: if any host cannot be mirrored, no HTTPRoute of that Ingress gets a mirror filter.
- Successful annotations record HTTPRoute destinations. Primary routing still migrates on mirror failure.

#### gRPC migration

`backend-protocol: GRPC` and `GRPCS` generate Gateway API **v1 GRPCRoutes**, not HTTPRoutes, as required by [AGC gRPC routing](https://aka.ms/agc/grpc). GRPCS additionally creates a service/port-scoped BackendTLSPolicy; GRPC leaves the backend unencrypted. GRPCS migration rejects Services that require TLS on multiple ports, including ports used by other HTTPS/GRPCS Ingresses in the same namespace.

Both require frontend TLS termination: provide a matching Ingress `spec.tls` entry with `secretName`. HTTPS listeners, cross-namespace Gateway parent references, and certificate ReferenceGrants are retained. Cleartext frontends are rejected rather than generated.

| Ingress path | GRPCRoute match |
|---|---|
| Prefix `/` | All gRPC requests |
| Prefix `/package.Service` (optional trailing `/`) | Exact service, any method |
| Exact or Prefix `/package.Service/Method` | Exact service and method |

Prefix matching respects whole path segments, not partial method-name prefixes. Repeated rules for a host become one route; reports list deduplicated `grpcRoutes` separately from `httpRoutes`. Directory, combined-file, stdout, and dry-run outputs support this kind.

Migration fails closed for the entire gRPC Ingress if any path/backend cannot be represented, including regex/ImplementationSpecific paths, non-RPC paths, unresolvable named ports, resource/default backends, and more than 16 rules per host. HTTP-only annotations (rewrites, URL redirects, affinity, canary, CORS, mirroring, timeouts), unhandled TLS/authentication settings, and unknown `nginx.ingress.kubernetes.io/` annotations are reported as errors, not silently dropped. Non-NGINX annotations (for example cert-manager or Helm metadata) are reported as unsupported, as for HTTP Ingresses, and do not block migration. `ssl-redirect` and `force-ssl-redirect` accept boolean values; when enabled, they create a separate port-80 HTTPRoute redirecting to HTTPS. `use-regex` is accepted only when false (`false`, `0`, etc.); invalid booleans fail migration. `ssl-ciphers` retains the existing frontend-policy approximation warning.

Any non-gRPC Ingress with the exact same hostname string as a gRPC Ingress (with or without TLS) causes the gRPC Ingress to be rejected; use a dedicated hostname for gRPC. Exact and wildcard hostnames use separate listeners; identical wildcard hostnames still conflict. Rules without a host do not conflict with named hosts. Host-wide NGINX regex/rewrite effects (including invalid `use-regex` values on the same hostname) and conflicting backend TLS requirements on the same Service port are also rejected. AGIC remains HTTP/HTTPS only; no gRPC AGIC annotation is introduced.

## Migration Report

The utility generates a detailed migration report that includes:

- **Input Resources**: List of ingresses processed
- **Migrated Resources**: Gateway API resources created
- **Annotation Status**: Per-annotation migration status
  - `completed`: Successfully migrated
  - `warning`: Migrated with notes
  - `not-supported`: No AGC equivalent
  - `error`: Migration failed
- **Issues and Recommendations**: Actionable guidance for manual steps

## Project Structure

```
agicmigration/
├── aggregation/       # Resource collection from cluster/files
├── cmd/               # CLI entry point
├── conversion/        # Core conversion logic
│   └── providers/     # Provider implementations
│       ├── agic/      # AGIC annotation handlers
│       └── nginx/     # NGINX annotation handlers
├── crds/              # Custom Resource Definitions (Gateway API ALB extensions)
├── e2e/               # End-to-end tests
├── logging/           # Logging utilities
├── migration/         # High-level migration orchestration
├── output/            # Output formatting and writing
├── reporting/         # Migration report generation
├── resources/         # Resource types, annotations, and issue codes
└── testutil/          # Test utilities
```

## Adding a New Provider

To add support for a new ingress controller:

1. Create a new package under `conversion/providers/<name>/`
2. Implement the `Provider` interface with `GetAnnotationHandlers()`
3. Register the provider in `migration/migration.go`
4. Add issue codes to `resources/<name>_issues.go`

See [conversion/provider.go](conversion/provider.go) for details.

> **Note:** you may also need to make changes to aggregation/ and migration/ until the provider interface is expanded to include these aspects.
