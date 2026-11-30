package e2e

import "github.com/SamWang8891/agent-call/server/internal/auth"

func hashHex(s string) string { return auth.Hash(s) }

func verify(secret, body []byte, header string) bool { return auth.VerifyWebhook(secret, body, header) }
