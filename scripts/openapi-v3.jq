# Keep the v3 name while respecting the requirements from Swagger v2.
def rename_bearer:
  with_entries(if .key == "BearerAuth" then .key = "bearerAuth" else . end);

.servers = [
  {"url": "https://services.pref.rio/rmi/v1", "description": "Production"},
  {"url": "https://services.staging.app.dados.rio/rmi/v1", "description": "Staging"}
]
| .components.securitySchemes |= (
    rename_bearer
    | .bearerAuth = {"type": "http", "scheme": "bearer", "bearerFormat": "JWT"}
  )
| .security[]? |= rename_bearer
| .paths[] |= with_entries(
    if (.key | IN("get", "put", "post", "delete", "options", "head", "patch", "trace")) then
      .value.security[]? |= rename_bearer
    else
      .
    end
  )
