package resources

const (
	IssueNGINXReadTimeoutSemantics IssueCode = 1400
)

func init() {
	IssueLibrary[IssueNGINXReadTimeoutSemantics] = IssueLibraryEntry{
		Code:           IssueNGINXReadTimeoutSemantics,
		Level:          IssueLevelWarning,
		Description:    "NGINX proxy-read-timeout is an idle timeout between backend reads; HTTPRoute request timeout limits the entire request.",
		Recommendation: "Review HTTPRoute rules[].timeouts.request for long-running and streaming requests. A value of 0s disables the Gateway API request timeout.",
	}
}
