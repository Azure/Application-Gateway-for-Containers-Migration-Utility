package resources

const (
	IssueNGINXRedirectQueryPreserved      IssueCode = 1600
	IssueNGINXRedirectCodeDefaulted       IssueCode = 1601
	IssueNGINXAnnotationIgnoredByRedirect IssueCode = 1602
)

func init() {
	IssueLibrary[IssueNGINXAnnotationIgnoredByRedirect] = IssueLibraryEntry{
		Code:           IssueNGINXAnnotationIgnoredByRedirect,
		Level:          IssueLevelWarning,
		Description:    "The annotation has no effect because the NGINX location returns a URL redirect instead of forwarding to the backend.",
		Recommendation: "The URL redirect takes precedence; no URLRewrite filter is generated for rewrite-target or upstream-vhost, " +
			"and no BackendTLSPolicy is generated for backend-protocol. rewrite-target still migrates path matches as regular expressions.",
	}
	IssueLibrary[IssueNGINXRedirectQueryPreserved] = IssueLibraryEntry{
		Code:           IssueNGINXRedirectQueryPreserved,
		Level:          IssueLevelWarning,
		Description:    "Gateway API redirects preserve the incoming query string; a static NGINX redirect URL can discard it.",
		Recommendation: "Verify redirect behavior for requests containing query parameters before deploying.",
	}
	IssueLibrary[IssueNGINXRedirectCodeDefaulted] = IssueLibraryEntry{
		Code:        IssueNGINXRedirectCodeDefaulted,
		Level:       IssueLevelWarning,
		Description: "The NGINX redirect code is outside the range NGINX accepts, so NGINX falls back to its default redirect code.",
		Recommendation: "The migrated redirect uses the NGINX default (302 for temporal-redirect, 301 for permanent-redirect). " +
			"Set a supported code (temporal: 301, 302, 303, 307; permanent: 301, 302, 303, 307, 308) to make the intent explicit.",
	}
}
