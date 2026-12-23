# Licence revocation

Code: `engine/internal/licensing` (`admin.go`, `issue.go`). The public engine does not mount these routes; a private build does ([EXTENDING](../EXTENDING.md)).

- `POST /v1/admin/licenses/{id}/revoke` and `/restore`, needing the `license_revocation` permission.
  - Revoke also revokes the licence's active activations. Repeating it changes nothing.
  - Restore makes a licence active again unless it has expired (409 `LICENSE_EXPIRED`). Devices must activate again.
- `RevocationFeed` serves `GET /v1/pro/revocations`: public, read only, `{"ids":[...],"updatedAt":"<ISO>"}`, `cache-control: public, max-age=60`. The private build names the store; it never comes from the request.
