package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

var digitsOnly = regexp.MustCompile(`\D`)

type cpfLookupRequest struct {
	ListaCPF []string `json:"listaCpf"`
}

type apiError struct {
	Error   string `json:"error"`
	Details string `json:"details,omitempty"`
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int    `json:"expires_in"`
}

type server struct {
	client *serproClient
}

type serproConfig struct {
	httpClient       *http.Client
	tokenURL         string
	consultaURL      string
	clientID         string
	clientSecret     string
	expirationWindow time.Duration
}

type serproClient struct {
	cfg serproConfig

	mu          sync.Mutex
	cachedToken tokenResponse
	tokenExpiry time.Time
}

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}

	srv := &server{
		client: newSerproClient(cfg),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", healthHandler)
	mux.HandleFunc("POST /v2/consulta/cpf", srv.consultaCPFHandler)

	addr := envOrDefault("ADDR", ":8080")
	log.Printf("CPF API listening on %s", addr)

	if err := http.ListenAndServe(addr, withJSONContentType(mux)); err != nil {
		log.Fatal(err)
	}
}

func healthHandler(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"service": "consulta-cpf",
	})
}

func (s *server) consultaCPFHandler(w http.ResponseWriter, r *http.Request) {
	userCPF := normalizeCPF(r.Header.Get("x-cpf-usuario"))
	if userCPF == "" {
		writeJSON(w, http.StatusUnauthorized, apiError{
			Error:   "missing_header",
			Details: "header x-cpf-usuario is required",
		})
		return
	}

	if err := validateCPF(userCPF); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{
			Error:   "invalid_header",
			Details: "header x-cpf-usuario must be a valid CPF",
		})
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{
			Error:   "invalid_body",
			Details: "request body could not be read",
		})
		return
	}

	var req cpfLookupRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{
			Error:   "invalid_json",
			Details: "request body must be valid JSON",
		})
		return
	}

	if len(req.ListaCPF) == 0 {
		writeJSON(w, http.StatusPreconditionFailed, apiError{
			Error:   "missing_listaCpf",
			Details: "at least one CPF must be provided",
		})
		return
	}

	if len(req.ListaCPF) > 50 {
		writeJSON(w, http.StatusBadRequest, apiError{
			Error:   "limit_exceeded",
			Details: "listaCpf supports a maximum of 50 CPFs",
		})
		return
	}

	for _, rawCPF := range req.ListaCPF {
		if err := validateCPF(normalizeCPF(rawCPF)); err != nil {
			writeJSON(w, http.StatusBadRequest, apiError{
				Error:   "invalid_cpf",
				Details: "all CPFs in listaCpf must be valid",
			})
			return
		}
	}

	status, responseBody, err := s.client.consultaCPF(r.Context(), userCPF, body)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, apiError{
			Error:   "serpro_request_failed",
			Details: err.Error(),
		})
		return
	}

	w.WriteHeader(status)
	_, _ = w.Write(responseBody)
}

func withJSONContentType(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func loadConfig() (serproConfig, error) {
	baseURL := strings.TrimRight(envOrDefault("SERPRO_BASE_URL", "https://h-apigateway.conectagov.np.estaleiro.serpro.gov.br"), "/")
	clientID := strings.TrimSpace(os.Getenv("SERPRO_CLIENT_ID"))
	clientSecret := strings.TrimSpace(os.Getenv("SERPRO_CLIENT_SECRET"))

	if clientID == "" {
		return serproConfig{}, errors.New("SERPRO_CLIENT_ID is required")
	}
	if clientSecret == "" {
		return serproConfig{}, errors.New("SERPRO_CLIENT_SECRET is required")
	}

	timeout := 30 * time.Second
	if raw := strings.TrimSpace(os.Getenv("HTTP_TIMEOUT")); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil {
			return serproConfig{}, fmt.Errorf("invalid HTTP_TIMEOUT: %w", err)
		}
		timeout = parsed
	}

	expirationWindow := 5 * time.Minute
	if raw := strings.TrimSpace(os.Getenv("TOKEN_EXPIRATION_WINDOW")); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil {
			return serproConfig{}, fmt.Errorf("invalid TOKEN_EXPIRATION_WINDOW: %w", err)
		}
		expirationWindow = parsed
	}

	return serproConfig{
		httpClient: &http.Client{
			Timeout: timeout,
		},
		tokenURL:         envOrDefault("SERPRO_TOKEN_URL", baseURL+"/oauth2/jwt-token"),
		consultaURL:      envOrDefault("SERPRO_CONSULTA_URL", baseURL+"/api-cpf-light/v2/consulta/cpf"),
		clientID:         clientID,
		clientSecret:     clientSecret,
		expirationWindow: expirationWindow,
	}, nil
}

func newSerproClient(cfg serproConfig) *serproClient {
	return &serproClient{cfg: cfg}
}

func (c *serproClient) consultaCPF(ctx context.Context, userCPF string, body []byte) (int, []byte, error) {
	token, err := c.getAccessToken(ctx)
	if err != nil {
		return 0, nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.consultaURL, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-cpf-usuario", userCPF)
	req.Header.Set("Authorization", token.TokenType+" "+token.AccessToken)

	resp, err := c.cfg.httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	responseBody, err := readAndClose(resp.Body)
	if err != nil {
		return 0, nil, err
	}

	return resp.StatusCode, responseBody, nil
}

func (c *serproClient) getAccessToken(ctx context.Context) (tokenResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.cachedToken.AccessToken != "" && time.Now().Before(c.tokenExpiry.Add(-c.cfg.expirationWindow)) {
		return c.cachedToken, nil
	}

	form := url.Values{}
	form.Set("grant_type", "client_credentials")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return tokenResponse{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(c.cfg.clientID+":"+c.cfg.clientSecret)))

	resp, err := c.cfg.httpClient.Do(req)
	if err != nil {
		return tokenResponse{}, err
	}
	body, err := readAndClose(resp.Body)
	if err != nil {
		return tokenResponse{}, err
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return tokenResponse{}, fmt.Errorf("token request failed with status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var token tokenResponse
	if err := json.Unmarshal(body, &token); err != nil {
		return tokenResponse{}, fmt.Errorf("token response could not be decoded: %w", err)
	}

	if token.AccessToken == "" {
		return tokenResponse{}, errors.New("token response did not contain access_token")
	}
	if token.TokenType == "" {
		token.TokenType = "Bearer"
	}

	expiry, err := jwtExpiry(token.AccessToken)
	if err != nil {
		if token.ExpiresIn <= 0 {
			return tokenResponse{}, fmt.Errorf("could not determine token expiry: %w", err)
		}
		expiry = time.Now().Add(time.Duration(token.ExpiresIn) * time.Second)
	}

	c.cachedToken = token
	c.tokenExpiry = expiry
	return token, nil
}

func jwtExpiry(token string) (time.Time, error) {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return time.Time{}, errors.New("jwt token is malformed")
	}

	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, err
	}

	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return time.Time{}, err
	}
	if claims.Exp == 0 {
		return time.Time{}, errors.New("jwt token does not include exp")
	}

	return time.Unix(claims.Exp, 0), nil
}

func envOrDefault(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func normalizeCPF(value string) string {
	return digitsOnly.ReplaceAllString(strings.TrimSpace(value), "")
}

func validateCPF(cpf string) error {
	if len(cpf) != 11 {
		return errors.New("cpf must have 11 digits")
	}

	allSame := true
	for i := 1; i < len(cpf); i++ {
		if cpf[i] != cpf[0] {
			allSame = false
			break
		}
	}
	if allSame {
		return errors.New("cpf cannot repeat the same digit")
	}

	d1 := cpfDigit(cpf[:9], 10)
	d2 := cpfDigit(cpf[:10], 11)
	if cpf[9] != byte('0'+d1) || cpf[10] != byte('0'+d2) {
		return errors.New("cpf check digits are invalid")
	}

	return nil
}

func cpfDigit(base string, weight int) int {
	sum := 0
	for _, r := range base {
		sum += int(r-'0') * weight
		weight--
	}

	mod := (sum * 10) % 11
	if mod == 10 {
		return 0
	}
	return mod
}

func readAndClose(body io.ReadCloser) ([]byte, error) {
	data, readErr := io.ReadAll(body)
	closeErr := body.Close()
	if readErr != nil && closeErr != nil {
		return nil, errors.Join(readErr, closeErr)
	}
	if readErr != nil {
		return nil, readErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return data, nil
}
