# Accepted breaking changes

`make api-breaking` fails on every change that oasdiff rates as an error or
a warning. A change that was reviewed and accepted anyway is listed here,
one per line, and oasdiff then ignores it.

A line names the method and the path of the operation (or the word that
oasdiff uses for shared schemas) and the text of the change as oasdiff
prints it with `--format singleline`, and starts with the date and the
reason. oasdiff matches a line on those two parts only, so prose without a
path is never read as an exception.

A line goes once a release holds its change: the gate compares with the
newest release.

- 2026-12-24, accepted by the project's author: the forms of an intent before settings leave the API: settings are the only one; what an earlier release saved in them can be read, converted and deleted. GET /api/v1alpha1/clusters/{clusterId}/config-imports/{id}/differences api path removed without deprecation
- 2026-12-24, the same: GET /api/v1alpha1/clusters/{clusterId}/config-imports/{id}/machines/{machineId}/preview api path removed without deprecation
- 2026-12-24, the same: GET /api/v1alpha1/clusters/{clusterId}/config-imports/{id}/proposal removed the required property `form` from the response with the `200` status
- 2026-12-24, the same: POST /api/v1alpha1/clusters/{clusterId}/config-imports/{id}/resolution the request property `addMachines` became required
- 2026-12-24, the same: POST /api/v1alpha1/clusters/{clusterId}/config-imports/{id}/resolution the `addMachines` request property's minItems was set to `1`
- 2026-12-24, the same: POST /api/v1alpha1/clusters/{clusterId}/config-imports/{id}/resolution removed the required property `form` from the response with the `201` status
- 2026-12-24, the same: POST /api/v1alpha1/clusters/{clusterId}/config-imports/{id}/resolution-plan the request property `addMachines` became required
- 2026-12-24, the same: POST /api/v1alpha1/clusters/{clusterId}/config-imports/{id}/resolution-plan the `addMachines` request property's minItems was set to `1`
- 2026-12-24, the same: POST /api/v1alpha1/clusters/{clusterId}/config-imports/{id}/save removed the required property `form` from the response with the `201` status
- 2026-12-24, the same: GET /api/v1alpha1/clusters/{clusterId}/intent removed the required property `form` from the response with the `200` status
- 2026-12-24, the same: POST /api/v1alpha1/clusters/{clusterId}/intent removed the required property `form` from the response with the `201` status
- 2026-12-24, the same: PUT /api/v1alpha1/clusters/{clusterId}/intent removed the required property `form` from the response with the `200` status
- 2026-12-24, the same: POST /api/v1alpha1/clusters/{clusterId}/intent/edits removed the required property `form` from the response with the `200` status
- 2026-12-24, the same: GET /api/v1alpha1/clusters/{clusterId}/intent/import-proposal api path removed without deprecation
- 2026-12-24, the same: POST /api/v1alpha1/clusters/{clusterId}/intent/reverts removed the required property `intent/form` from the response with the `200` status
- 2026-12-24, the same: GET /api/v1alpha1/clusters/{clusterId}/intent/versions removed the required property `items/items/form` from the response with the `200` status
- 2026-12-24, the same: GET /api/v1alpha1/clusters/{clusterId}/intent/versions/{version} removed the required property `form` from the response with the `200` status
- 2026-12-24, the same: POST /api/v1alpha1/clusters/{clusterId}/apply-requests removed the request property `configImportId`
- 2026-12-24, the same: POST /api/v1alpha1/clusters/{clusterId}/apply-requests removed the request property `previewed`
- 2026-12-24, the same: GET /api/v1alpha1/clusters/{clusterId}/config-imports/{id}/proposal deleted the `query` request parameter `form`
- 2026-12-24, the same: POST /api/v1alpha1/clusters/{clusterId}/config-imports/{id}/resolution removed the request property `take`
- 2026-12-24, the same: POST /api/v1alpha1/clusters/{clusterId}/config-imports/{id}/resolution-plan removed the request property `take`
- 2026-12-24, the same: POST /api/v1alpha1/clusters/{clusterId}/config-imports/{id}/save removed the request property `form`
- 2026-12-24, the same: POST /api/v1alpha1/clusters/{clusterId}/intent/reverts removed the request property `choices`
- 2026-12-24, the same: POST /api/v1alpha1/clusters/{clusterId}/intent/validation removed the request property `form`
