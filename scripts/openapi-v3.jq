# Keep the v3 name while respecting the requirements from Swagger v2.
def rename_bearer:
  with_entries(if .key == "BearerAuth" then .key = "bearerAuth" else . end);

# Swagger v2 expresses an optional JWT as an optional Authorization header.
# In v3 that header is ignored as a parameter; use two security alternatives.
def optional_authorization:
  .in == "header" and ((.name // "") | ascii_downcase) == "authorization" and .required != true;

def normalize_operation_security:
  (.security[]? |= rename_bearer)
  | if (has("security") | not) and any(.parameters[]?; optional_authorization) then
      .security = [{"bearerAuth": []}, {}]
      | .parameters |= map(select(optional_authorization | not))
    else
      .
    end;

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
      .value |= normalize_operation_security
    else
      .
    end
  )
