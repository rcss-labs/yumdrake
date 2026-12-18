package spec

// UseSnykCheck is the snyk-check step: it reads Snyk Container's findings of
// an ECR image (Step.Image, a repository URI with a tag or a digest) and
// judges them with the scan gate in Step.Scan, whose Sources is always
// [ScanSourceSnyk]. It copies nothing and changes nothing.
const UseSnykCheck = "snyk-check"
