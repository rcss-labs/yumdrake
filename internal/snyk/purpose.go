// Package snyk calls the Snyk API with one service-account token: the REST
// API (pinned to RESTVersion) to find a container image by its config digest
// and the projects of its targets, and the v1 API for the project snapshots
// of that image and their issues. It only reads.
//
// Matching is by image ID, which Snyk takes from the image manifest's
// config.digest (snyk-docker-plugin: getImageIdFromManifest). The endpoints:
//
//   - GET  {base}/rest/orgs/{org_id}?version=RESTVersion (Org; the admin test button)
//   - GET  {base}/rest/orgs/{org_id}/container_images?image_ids=sha256:…&version=RESTVersion
//   - GET  {base}/rest/orgs/{org_id}/container_images/{image_id}/relationships/image_target_refs?version=RESTVersion
//   - GET  {base}/rest/orgs/{org_id}/projects?target_id=…&target_reference=…&version=RESTVersion
//   - POST {base}/v1/org/{org_id}/project/{project_id}/history  {"filters":{"imageId":"sha256:…"}}
//   - POST {base}/v1/org/{org_id}/project/{project_id}/history/{snapshot_id}/aggregated-issues
//
// Every request sends "Authorization: token <token>". REST pages follow
// links.next (relative to {base}); v1 history pages by page/perPage.
package snyk

// TokenPurpose names the secret-encryption purpose under which the Snyk API
// token is stored.
const TokenPurpose = "snyk-connection"

// RESTVersion is the REST API version every REST request names. Every
// endpoint used is GA at this version.
const RESTVersion = "2024-10-15"
