package mcp

import "net/http"

const (
	errCodeCrossOriginForbidden   = "cross_origin_forbidden"
	errCodeInvalidClientMetadata  = "invalid_client_metadata"
	errCodeInvalidGrant           = "invalid_grant"
	errCodeInvalidRedirectURI     = "invalid_redirect_uri"
	errCodeInvalidRequest         = "invalid_request"
	errCodeInvalidTarget          = "invalid_target"
	errCodeMethodNotAllowed       = "method_not_allowed"
	errCodeRequestTooLarge        = "request_too_large"
	errCodeServerError            = "server_error"
	errCodeTemporarilyUnavailable = "temporarily_unavailable"
	errCodeUnauthorized           = "unauthorized"
	errCodeUnsupportedGrantType   = "unsupported_grant_type"
	errCodeUnsupportedMediaType   = "unsupported_media_type"
)

const (
	errDescAuthCodeAlreadyUsed       = "Authorization code already used."
	errDescAuthCodeBindingMismatch   = "Authorization code binding mismatch."
	errDescAuthCodeStoreFull         = "Authorization code store at capacity."
	errDescAuthenticationRequired    = "Authentication required."
	errDescClientIDMismatch          = "Client ID does not match token."
	errDescClientRegistrationTooBig  = "Client registration exceeds maximum size."
	errDescDuplicateTokenParams      = "Duplicate token parameters."
	errDescInvalidAcceptHeader       = "Accept must include application/json and text/event-stream."
	errDescInvalidAuthCode           = "Invalid or expired authorization code."
	errDescInvalidClientJSON         = "Invalid client registration JSON."
	errDescInvalidClientMetadata     = "Invalid client registration metadata."
	errDescInvalidClientName         = "Invalid client_name."
	errDescInvalidFormContentType    = "Content-Type must be application/x-www-form-urlencoded."
	errDescInvalidJSONContentType    = "Content-Type must be application/json."
	errDescInvalidRedirectURI        = "Invalid redirect URI."
	errDescInvalidRefreshToken       = "Invalid or expired refresh token."
	errDescInvalidRequestUnicode     = "Request contains invalid UTF-8 or unpaired UTF-16 surrogates."
	errDescInvalidUTF8JSON           = "Request body must be valid UTF-8 JSON."
	errDescJournalServiceUnavailable = "Journal service unavailable."
	errDescMalformedFormBody         = "Malformed form body."
	errDescMethodNotAllowed          = "Method not allowed."
	errDescMissingAuthCodeParams     = "Missing required parameters: code, redirect_uri, client_id, and code_verifier."
	errDescMissingGrantType          = "Missing grant_type parameter."
	errDescMissingRefreshToken       = "Missing refresh_token parameter."
	errDescOriginNotAllowed          = "Origin not allowed."
	errDescPKCEVerificationFailed    = "PKCE verification failed."
	errDescProviderRevoked           = "Provider authorization revoked."
	errDescProviderUnavailable       = "Provider temporarily unavailable."
	errDescRateLimitExceeded         = "Rate limit exceeded."
	errDescRefreshTokenReused        = "Refresh token already used or revoked."
	errDescRefreshTrackerFull        = "Refresh token tracker at capacity."
	errDescRefreshTrackerUnavailable = "Refresh token tracker unavailable."
	errDescRequestTooLarge           = "Request body exceeds maximum size."
	errDescResourceMismatch          = "Resource does not match server."
	errDescServerError               = "Unable to complete the request."
	errDescSessionExpired            = "Session has expired."
	errDescStorageUnavailable        = "Journal storage is temporarily unavailable."
	errDescTokenAuthMethodNone       = "The token_endpoint_auth_method value must be none."
	errDescUnableToIssueAccessToken  = "Unable to issue access token."
	errDescUnableToIssueFamily       = "Unable to issue refresh family."
	errDescUnableToIssueRefreshToken = "Unable to issue refresh token."
	errDescUnableToReadBody          = "Unable to read request body."
	errDescUnableToRegisterClient    = "Unable to register client."
	errDescUnsupportedGrantType      = "Unsupported grant_type."
	errDescUnsupportedGrantTypes     = "Unsupported grant_types."
	errDescUnsupportedRespTypes      = "Unsupported response_types."
	errDescValidatorUnavailable      = "Provider validator unavailable."
)

type oauthErrorResponse struct {
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description,omitempty"`
}

func writeOAuthError(w http.ResponseWriter, status int, code, description string) {
	writeOAuthJSON(w, status, oauthErrorResponse{
		Error:            code,
		ErrorDescription: description,
	})
}
