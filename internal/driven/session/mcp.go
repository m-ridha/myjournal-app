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

func (c *Codec) EncodeMCPClient(value provider.MCPClient) (string, error) {
	return encode(c.secret, value, []byte(aadMCPClient))
}

func (c *Codec) DecodeMCPClient(value string) (provider.MCPClient, error) {
	var client provider.MCPClient
	err := decode(c.secret, value, []byte(aadMCPClient), &client)
	return client, err
}

func (c *Codec) EncodeMCPAuthorizeTx(value provider.MCPAuthorizeTx) (string, error) {
	return encode(c.secret, value, []byte(aadMCPAuthorizeTx))
}

func (c *Codec) DecodeMCPAuthorizeTx(value string) (provider.MCPAuthorizeTx, error) {
	var tx provider.MCPAuthorizeTx
	err := decode(c.secret, value, []byte(aadMCPAuthorizeTx), &tx)
	return tx, err
}

func (c *Codec) EncodeMCPAuthCode(value provider.MCPAuthCode) (string, error) {
	return encode(c.secret, value, []byte(aadMCPAuthCode))
}

func (c *Codec) DecodeMCPAuthCode(value string) (provider.MCPAuthCode, error) {
	var code provider.MCPAuthCode
	err := decode(c.secret, value, []byte(aadMCPAuthCode), &code)
	return code, err
}

func (c *Codec) EncodeMCPAccessToken(value provider.MCPAccessToken) (string, error) {
	return encode(c.secret, value, []byte(aadMCPAccess))
}

func (c *Codec) DecodeMCPAccessToken(value string) (provider.MCPAccessToken, error) {
	var token provider.MCPAccessToken
	err := decode(c.secret, value, []byte(aadMCPAccess), &token)
	return token, err
}

func (c *Codec) EncodeMCPRefreshToken(value provider.MCPRefreshToken) (string, error) {
	return encode(c.secret, value, []byte(aadMCPRefresh))
}

func (c *Codec) DecodeMCPRefreshToken(value string) (provider.MCPRefreshToken, error) {
	var token provider.MCPRefreshToken
	err := decode(c.secret, value, []byte(aadMCPRefresh), &token)
	return token, err
}
