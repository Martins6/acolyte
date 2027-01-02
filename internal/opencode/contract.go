package opencode

// PinnedOpenCodeVersion is the OpenCode release whose V2 OpenAPI contract is
// vendored under contract/openapi-v2.7.0.json. CI installs this exact version
// for the live E2E suite.
const PinnedOpenCodeVersion = "2.7.0"

// PinnedOpenAPISHA256 is the SHA-256 of contract/openapi-v2.7.0.json. The
// contract test fails when the vendored file changes without this pin being
// updated, making an API refresh a deliberate reviewable step.
const PinnedOpenAPISHA256 = "341641b7e16f4553b0a0efb8dc451ec84568ecfbf99a28034760480ddd53d830"
