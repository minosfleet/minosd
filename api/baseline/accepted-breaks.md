# Accepted breaking changes

`make api-breaking` fails on every change that oasdiff rates as an error or
a warning. A change that was reviewed and accepted anyway is listed here,
one per line, and oasdiff then ignores it.

A line names the method and the path of the operation (or the word that
oasdiff uses for shared schemas) and the text of the change as oasdiff
prints it with `--format singleline`, and starts with the date and the
reason. oasdiff matches a line on those two parts only, so prose without a
path is never read as an exception.

- 2026-11-24, accepted by the project's author: the new attachment state `detached` (the agent's goodbye); no release has shipped this contract, and state enums become extensible before the first release. GET /api/v1alpha1/clusters added the new `detached` enum value to the `items/items/attachment/state` response property for the response status `200`
- 2026-11-24, accepted by the project's author: the new attachment state `detached` (the agent's goodbye); no release has shipped this contract, and state enums become extensible before the first release. POST /api/v1alpha1/clusters added the new `detached` enum value to the `attachment/state` response property for the response status `201`
- 2026-11-24, accepted by the project's author: the new attachment state `detached` (the agent's goodbye); no release has shipped this contract, and state enums become extensible before the first release. GET /api/v1alpha1/clusters/{id} added the new `detached` enum value to the `attachment/state` response property for the response status `200`
- 2026-11-24, accepted by the project's author: the new attachment state `detached` (the agent's goodbye); no release has shipped this contract, and state enums become extensible before the first release. PUT /api/v1alpha1/clusters/{id} added the new `detached` enum value to the `attachment/state` response property for the response status `200`
- 2026-12-08, accepted by the project's author: the history lists upgrade requests, a new entry kind; the API is an alpha, and the console that reads it ships in the same binary. GET /api/v1alpha1/clusters/{clusterId}/history added `#/components/schemas/HistoryUpgradeEntry` to the `items/items` response property `oneOf` list for the response status `200`
- 2026-12-18, accepted by the main session for the project's author to review: a layer may name its machine by keys, a new target kind; the API is an alpha, and the console that reads it ships in the same binary and shows a kind it does not know plainly. GET /api/v1alpha1/clusters/{clusterId}/config-imports/{id}/proposal added `#/components/schemas/IntentLayerMatchTarget` to the `parts/items/target` response property `oneOf` list for the response status `200`
- 2026-12-18, the same new target kind: GET /api/v1alpha1/clusters/{clusterId}/config-imports/{id}/proposal added `#/components/schemas/IntentLayerMatchTarget` to the `refusedParts/items/target` response property `oneOf` list for the response status `200`
- 2026-12-18, the same new target kind: GET /api/v1alpha1/clusters/{clusterId}/intent/import-proposal added `#/components/schemas/IntentLayerMatchTarget` to the `parts/items/target` response property `oneOf` list for the response status `200`
- 2026-12-18, the same new target kind: GET /api/v1alpha1/clusters/{clusterId}/intent/import-proposal added `#/components/schemas/IntentLayerMatchTarget` to the `refusedParts/items/target` response property `oneOf` list for the response status `200`
- 2026-12-18, the same new target kind: GET /api/v1alpha1/clusters/{clusterId}/intent/layers added `#/components/schemas/IntentLayerMatchTarget` to the `items/items/target` response property `oneOf` list for the response status `200`
- 2026-12-18, the same new target kind: POST /api/v1alpha1/clusters/{clusterId}/intent/layers added `#/components/schemas/IntentLayerMatchTarget` to the `target` response property `oneOf` list for the response status `201`
- 2026-12-18, the same new target kind: GET /api/v1alpha1/clusters/{clusterId}/intent/layers/{layerId} added `#/components/schemas/IntentLayerMatchTarget` to the `target` response property `oneOf` list for the response status `200`
- 2026-12-18, the same new target kind: PUT /api/v1alpha1/clusters/{clusterId}/intent/layers/{layerId} added `#/components/schemas/IntentLayerMatchTarget` to the `target` response property `oneOf` list for the response status `200`
- 2026-12-18, the same new target kind: POST /api/v1alpha1/clusters/{clusterId}/intent/layers/{layerId}/edits added `#/components/schemas/IntentLayerMatchTarget` to the `target` response property `oneOf` list for the response status `200`
- 2026-12-18, the same new target kind: GET /api/v1alpha1/clusters/{clusterId}/intent/versions added `#/components/schemas/IntentLayerMatchTarget` to the `items/items/layers/items/target` response property `oneOf` list for the response status `200`
- 2026-12-18, the same new target kind: GET /api/v1alpha1/clusters/{clusterId}/intent/versions/{version} added `#/components/schemas/IntentLayerMatchTarget` to the `layers/items/target` response property `oneOf` list for the response status `200`
