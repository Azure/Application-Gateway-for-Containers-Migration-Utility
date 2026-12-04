package resources

const (
	IssueGRPCUnsupportedConfiguration IssueCode = 1300
	IssueGRPCAnnotationNotSupported   IssueCode = 1301
)

func init() {
	IssueLibrary[IssueGRPCUnsupportedConfiguration] = IssueLibraryEntry{
		Code:           IssueGRPCUnsupportedConfiguration,
		Level:          IssueLevelError,
		Description:    "The gRPC ingress cannot be represented safely as an AGC GRPCRoute; no route was generated.",
		Recommendation: "Use TLS termination and supported gRPC service/method matches. Review the error before retrying.",
	}
	IssueLibrary[IssueGRPCAnnotationNotSupported] = IssueLibraryEntry{
		Code:           IssueGRPCAnnotationNotSupported,
		Level:          IssueLevelError,
		Description:    "This annotation is not supported for gRPC migration; no route was generated.",
		Recommendation: "Configure the equivalent gRPC behavior explicitly before migrating; HTTP-only behavior cannot be copied to GRPCRoute.",
	}
}
