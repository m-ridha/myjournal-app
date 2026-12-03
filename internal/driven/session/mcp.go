package session

import (
	provider "myjournal-app/internal/core/connection"
)

const (
	aadMCPClient      = "mcp-dcr:v1"
	aadMCPAuthorizeTx = "mcp-auth-tx:v1"
	aadMCPAuthCode    = "mcp-code:v1"
	aadMCPAccess      = "mcp-access:v1"
	aadMCPRefresh     = "mcp-refresh:v1"
)

// EncodeMCPClient encrypts and seals a stateless DCR client registration.
func (c *Codec) EncodeMCPClient(value provider.MCPClient) (string, error) {
	return encode(c.secret, value, []byte(aadMCPClient))
}

// DecodeMCPClient authenticates and decrypts a stateless DCR client_id.
func (c *Codec) DecodeMCPClient(value string) (provider.MCPClient, error) {
	var client provider.MCPClient
	err := decode(c.secret, value, []byte(aadMCPClient), &client)
	return client, err
}

// EncodeMCPAuthorizeTx seals a pending MCP OAuth authorize transaction cookie.
func (c *Codec) EncodeMCPAuthorizeTx(value provider.MCPAuthorizeTx) (string, error) {
	return encode(c.secret, value, []byte(aadMCPAuthorizeTx))
}

// DecodeMCPAuthorizeTx verifies and decrypts a pending MCP OAuth authorize cookie.
func (c *Codec) DecodeMCPAuthorizeTx(value string) (provider.MCPAuthorizeTx, error) {
	var tx provider.MCPAuthorizeTx
	err := decode(c.secret, value, []byte(aadMCPAuthorizeTx), &tx)
	return tx, err
}

// EncodeMCPAuthCode seals a single-use MCP OAuth authorization code.
func (c *Codec) EncodeMCPAuthCode(value provider.MCPAuthCode) (string, error) {
	return encode(c.secret, value, []byte(aadMCPAuthCode))
}

// DecodeMCPAuthCode verifies and decrypts an MCP OAuth authorization code.
func (c *Codec) DecodeMCPAuthCode(value string) (provider.MCPAuthCode, error) {
	var code provider.MCPAuthCode
	err := decode(c.secret, value, []byte(aadMCPAuthCode), &code)
	return code, err
}

// EncodeMCPAccessToken seals an encrypted MCP Bearer access token.
func (c *Codec) EncodeMCPAccessToken(value provider.MCPAccessToken) (string, error) {
	return encode(c.secret, value, []byte(aadMCPAccess))
}

// DecodeMCPAccessToken verifies and decrypts an MCP Bearer access token.
func (c *Codec) DecodeMCPAccessToken(value string) (provider.MCPAccessToken, error) {
	var token provider.MCPAccessToken
	err := decode(c.secret, value, []byte(aadMCPAccess), &token)
	return token, err
}

// EncodeMCPRefreshToken seals an encrypted MCP OAuth refresh token.
func (c *Codec) EncodeMCPRefreshToken(value provider.MCPRefreshToken) (string, error) {
	return encode(c.secret, value, []byte(aadMCPRefresh))
}

// DecodeMCPRefreshToken verifies and decrypts an MCP OAuth refresh token.
func (c *Codec) DecodeMCPRefreshToken(value string) (provider.MCPRefreshToken, error) {
	var token provider.MCPRefreshToken
	err := decode(c.secret, value, []byte(aadMCPRefresh), &token)
	return token, err
}
