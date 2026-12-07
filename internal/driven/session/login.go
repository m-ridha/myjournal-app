package session

import (
	provider "myjournal-app/internal/core/connection"
)

const loginFlowPurpose = "oauth-login-v1"

func EncodeLoginFlow(secret string, flow provider.LoginFlow) (string, error) {
	return encode(secret, flow, []byte(loginFlowPurpose))
}

func DecodeLoginFlow(secret, value string) (provider.LoginFlow, error) {
	var flow provider.LoginFlow
	err := decode(secret, value, []byte(loginFlowPurpose), &flow)
	return flow, err
}
