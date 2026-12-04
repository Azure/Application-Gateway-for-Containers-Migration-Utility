package resources

const (
	IssueNGINXMirrorUnsupported   IssueCode = 1200
	IssueNGINXMirrorInvalid       IssueCode = 1201
	IssueNGINXMirrorCanaryIgnored IssueCode = 1202
)

func init() {
	IssueLibrary[IssueNGINXMirrorCanaryIgnored] = IssueLibraryEntry{
		Code:           IssueNGINXMirrorCanaryIgnored,
		Level:          IssueLevelWarning,
		Description:    "NGINX mirror annotations on a canary Ingress are ignored; no mirror filter was emitted.",
		Recommendation: "Configure mirroring on the main Ingress. Main-plus-canary mirroring requires manual configuration of the generated HTTPRoutes.",
	}
	IssueLibrary[IssueNGINXMirrorUnsupported] = IssueLibraryEntry{
		Code:           IssueNGINXMirrorUnsupported,
		Level:          IssueLevelNotSupported,
		Description:    "NGINX request mirroring cannot be represented without changing request behavior; no mirror filter was emitted.",
		Recommendation: "Review the reported reason and configure mirroring manually. Do not substitute an unrelated Service or apply a mirror-only rewrite to primary requests.",
	}
	IssueLibrary[IssueNGINXMirrorInvalid] = IssueLibraryEntry{
		Code:           IssueNGINXMirrorInvalid,
		Level:          IssueLevelError,
		Description:    "NGINX request mirroring has an invalid or unresolved destination; no mirror filter was emitted.",
		Recommendation: "Provide a valid HTTP target and the existing destination Service (including its Service ports) or a matching numeric Ingress backend reference.",
	}
}
