# consulta-cpf

Simple Go API to validate CPF input, generate a SERPRO access token, and proxy the CPF-Light JSON response.

## Endpoints

- `GET /health`
- `POST /v2/consulta/cpf`

## Request

Header required:

- `x-cpf-usuario: 77689062768`

JSON body:

```json
{
  "listaCpf": [
    "77689062768",
    "00045024936"
  ]
}
```

## Environment Variables

Required:

- `SERPRO_CLIENT_ID`
- `SERPRO_CLIENT_SECRET`

Optional:

- `ADDR` default `:8080`
- `SERPRO_BASE_URL` default `https://h-apigateway.conectagov.np.estaleiro.serpro.gov.br`
- `SERPRO_TOKEN_URL` overrides the token URL derived from `SERPRO_BASE_URL`
- `SERPRO_CONSULTA_URL` overrides the CPF-Light URL derived from `SERPRO_BASE_URL`
- `HTTP_TIMEOUT` default `30s`
- `TOKEN_EXPIRATION_WINDOW` default `5m`

## Run

This project expects Go 1.22+ installed locally.

```bash
export SERPRO_CLIENT_ID=your-client-id
export SERPRO_CLIENT_SECRET=your-client-secret
go run .
```

## Test In Postman

Method:

- `POST`

URL:

- `http://localhost:8080/v2/consulta/cpf`

Headers:

- `Content-Type: application/json`
- `x-cpf-usuario: 77689062768`

Body:

```json
{
  "listaCpf": [
    "77689062768",
    "00045024936",
    "01182101062"
  ]
}
```

Expected behavior:

- validates `x-cpf-usuario` as a CPF
- validates every CPF in `listaCpf`
- accepts up to `50` CPFs per request
- fetches and caches the SERPRO JWT token
- forwards the request to the real CPF-Light endpoint
- returns the upstream JSON response body

## Notes

- By default the API is configured for the SERPRO homologation base URL from `docs/api_cpf_light.json`.
- The JWT token is reused until it is close to expiration, then renewed automatically.
- If you need production, set `SERPRO_BASE_URL=https://apigateway.conectagov.estaleiro.serpro.gov.br`.
