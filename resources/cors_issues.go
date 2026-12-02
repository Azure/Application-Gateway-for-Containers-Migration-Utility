package resources

const (
	IssueNGINXCORSNotRepresentable    IssueCode = 1100
	IssueNGINXCORSWildcardOrigin      IssueCode = 1101
	IssueNGINXCORSWildcardCredentials IssueCode = 1102
	IssueNGINXCORSCanaryInherited     IssueCode = 1103
	IssueNGINXCORSCanaryMainCORS      IssueCode = 1104
)

func init() {
	IssueLibrary[IssueNGINXCORSNotRepresentable] = IssueLibraryEntry{
		Code:           IssueNGINXCORSNotRepresentable,
		Level:          IssueLevelError,
		Description:    "The NGINX CORS configuration cannot be represented safely by an AGC HTTPRoute CORS filter. No CORS filter was generated.",
		Recommendation: "Correct the reported settings or implement CORS in the application. Do not deploy the incomplete route without reviewing this error.",
	}
	IssueLibrary[IssueNGINXCORSWildcardOrigin] = IssueLibraryEntry{
		Code:           IssueNGINXCORSWildcardOrigin,
		Level:          IssueLevelWarning,
		Description:    "AGC wildcard CORS origin matching is limited to HTTP(S) origins; NGINX can also allow null and non-HTTP(S) origins.",
		Recommendation: "Review callers using opaque or custom-scheme origins and test preflight behavior before deploying. Prefer an explicit HTTP(S) origin list.",
	}
	IssueLibrary[IssueNGINXCORSWildcardCredentials] = IssueLibraryEntry{
		Code:           IssueNGINXCORSWildcardCredentials,
		Level:          IssueLevelWarning,
		Description:    "CORS allows any origin ('*') with credentials enabled. The generated CORS filter sets allowCredentials to false, so credentialed cross-origin requests are not allowed; browsers also reject them for the NGINX configuration.",
		Recommendation: "To allow credentialed cross-origin requests, list explicit trusted origins in nginx.ingress.kubernetes.io/cors-allow-origin.",
	}
	IssueLibrary[IssueNGINXCORSCanaryInherited] = IssueLibraryEntry{
		Code:           IssueNGINXCORSCanaryInherited,
		Level:          IssueLevelWarning,
		Description:    "CORS annotations on a canary Ingress are ignored. NGINX applies the main Ingress's CORS settings to canary traffic. No CORS filter was generated for the canary HTTPRoute.",
		Recommendation: "Manually apply the main Ingress's CORS filter to the canary HTTPRoute, or merge the canary backend into the main HTTPRoute rule.",
	}
	IssueLibrary[IssueNGINXCORSCanaryMainCORS] = IssueLibraryEntry{
		Code:           IssueNGINXCORSCanaryMainCORS,
		Level:          IssueLevelWarning,
		Description:    "The main Ingress for this canary Ingress enables CORS. NGINX applies the main Ingress's CORS settings to canary traffic, but the canary HTTPRoute has no CORS filter.",
		Recommendation: "Manually apply the main Ingress's CORS filter to the canary HTTPRoute, or merge the canary backend into the main HTTPRoute rule.",
	}
}
