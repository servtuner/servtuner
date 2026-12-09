package target

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestIsSecretName(t *testing.T) {
	secret := []string{"HF_TOKEN", "OPENAI_API_KEY", "admin_password", "client_secret", "Authorization", "X-Api-Key", "aws_secret_access_key", "credentials", "--api-key"}
	notSecret := []string{"max_num_batched_tokens", "--max-num-batched-tokens", "TOKENIZERS_PARALLELISM", "--tokenizer", "MODEL", "concurrency", "buffer_size", "VLLM_LOGGING_LEVEL"}
	for _, name := range secret {
		if !IsSecretName(name) {
			t.Errorf("IsSecretName(%q) = false, want true", name)
		}
	}
	for _, name := range notSecret {
		if IsSecretName(name) {
			t.Errorf("IsSecretName(%q) = true, want false", name)
		}
	}
}

func TestRedactEnv(t *testing.T) {
	tests := []struct {
		description string
		name        string
		value       string
		isIndirect  bool
		wantHidden  bool
	}{
		{"secretKeyRef is always redacted, whatever its name", "MODE", "", true, true},
		{"literal with a secret-looking name", "HF_TOKEN", "sentinel-secret-env-token", false, true},
		{"literal with an ordinary name", "VLLM_LOGGING_LEVEL", "INFO", false, false},
		{"literal URL with a password", "DATABASE_URL", "postgres://user:sentinel-secret-env-token@db:5432/x", false, true},
	}
	for _, test := range tests {
		t.Run(test.description, func(t *testing.T) {
			entry := RedactEnv(test.name, test.value, test.isIndirect)
			if entry.IsRedacted != test.wantHidden {
				t.Fatalf("IsRedacted = %v, want %v", entry.IsRedacted, test.wantHidden)
			}
			encoded, _ := json.Marshal(entry)
			if test.wantHidden && (entry.Value != nil || strings.Contains(string(encoded), "sentinel")) {
				t.Errorf("redacted entry carries a value: %s", encoded)
			}
			if !test.wantHidden && (entry.Value == nil || *entry.Value != test.value) {
				t.Errorf("ordinary entry lost its value: %s", encoded)
			}
		})
	}
}

func TestRedactArgs(t *testing.T) {
	got := RedactArgs([]string{
		"serve", "model", "--max-num-batched-tokens", "8192",
		"--api-key", "sentinel-secret-api-key-arg",
		"--hf-token=sentinel-secret-api-key-arg",
		"--max-num-seqs=256",
		"--proxy", "http://u:sentinel-secret-api-key-arg@proxy:3128",
	})
	want := []string{
		"serve", "model", "--max-num-batched-tokens", "8192",
		"--api-key", RedactedPlaceholder,
		"--hf-token=" + RedactedPlaceholder,
		"--max-num-seqs=256",
		"--proxy", RedactedPlaceholder,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("RedactArgs =\n %q\nwant\n %q", got, want)
	}
}

// TestRedactArgsSharedVector: the same vector as the api's
// test_argv_is_redacted_as_bench_redacts_it (api/tests/test_redact.py). A host's
// args reach the RunSpec through the api's copy of these rules and the snapshot
// through RedactArgs, so both must store the same thing.
func TestRedactArgsSharedVector(t *testing.T) {
	args := []string{"example/model-8b", "--hf-token", "abc", "--otlp-traces-endpoint=https://u:p@h/x", "--api-key=x", "--api-key", "x", "--max-num-batched-tokens=8192", "--tokenizer=t", "--port=8000"}
	want := []string{"example/model-8b", "--hf-token", "[REDACTED]", "[REDACTED]", "--api-key=[REDACTED]", "--api-key", "[REDACTED]", "--max-num-batched-tokens=8192", "--tokenizer=t", "--port=8000"}
	if got := RedactArgs(args); !slices.Equal(got, want) {
		t.Errorf("RedactArgs = %q, want %q", got, want)
	}
}

func TestRedactJSONHidesProviderKeysAndSecretFields(t *testing.T) {
	var document any
	if err := json.Unmarshal(readFixture(t, "bifrost-providers.json"), &document); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(RedactJSON(document))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range sentinelSecrets {
		if strings.Contains(string(encoded), secret) {
			t.Errorf("redacted document still contains %q:\n%s", secret, encoded)
		}
	}
	for _, kept := range []string{`"concurrency":1000`, `"buffer_size":5000`, `"X-Team":"servtuner"`, `"models":["test-model"]`, `"name":"primary"`} {
		if !strings.Contains(string(encoded), kept) {
			t.Errorf("redaction removed %s:\n%s", kept, encoded)
		}
	}
}

func TestRedactJSONKeepsBooleansAndDoesNotMutateInput(t *testing.T) {
	var document any
	if err := json.Unmarshal(readFixture(t, "bifrost-config.json"), &document); err != nil {
		t.Fatal(err)
	}
	original, _ := json.Marshal(document)
	redacted, _ := json.Marshal(RedactJSON(document))
	if !strings.Contains(string(redacted), `"is_enabled":true`) {
		t.Errorf("auth is_enabled flag was lost: %s", redacted)
	}
	if strings.Contains(string(redacted), "sentinel-secret-admin-password") {
		t.Errorf("admin password survived: %s", redacted)
	}
	after, _ := json.Marshal(document)
	if string(original) != string(after) {
		t.Error("RedactJSON modified its input")
	}
}

func TestRedactTextRemovesCredentialsAndKeepsTheMessage(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"The model is repeating the same chunk", "The model is repeating the same chunk"},
		{"model deepseek-r1-distill-qwen-32b-instruct-awq not found", "model deepseek-r1-distill-qwen-32b-instruct-awq not found"},
		{"max_tokens: 4096 is too large; token limit exceeded", "max_tokens: 4096 is too large; token limit exceeded"},
		{"key the-target-token is wrong", "key [REDACTED] is wrong"},
		{"Incorrect API key provided: sk-proj-****abcd. Check it.", "Incorrect API key provided: [REDACTED]. Check it."},
		{"Invalid API key 3f2b8c1e-9a4d-4e7b-8c2f-1a2b3c4d5e6f", "Invalid API key [REDACTED]"},
		{"key AKIAIOSFODNN7EXAMPLE", "key [REDACTED]"},
		{"secret wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY rejected", "secret [REDACTED] rejected"},
		{"upstream https://user:hunter2@proxy.example/v1?api_key=abc123def failed", "upstream [REDACTED]@proxy.example/v1?api_key=[REDACTED] failed"},
		{"jwt eyJhbGciOi.eyJzdWIiOi.c2lnbmF0dXJl expired", "jwt [REDACTED] expired"},
		{"Authorization: Basic dXNlcjpwYXNz", "Authorization: [REDACTED]"},
		{"Authorization: Bearer abc.def rejected", "Authorization: [REDACTED] rejected"},
		{"sent Bearer abc123.def456", "sent Bearer [REDACTED]"},
		{"error: api_key=abc123 is not valid", "error: api_key=[REDACTED] is not valid"},
		{"detail: token=abc123; retry", "detail: token=[REDACTED]; retry"},
		{"Cookie: session=abcd1234", "Cookie: [REDACTED]"},
		{`{"error": "denied", "api_key": "abc123def"}`, `{"error": "denied", "api_key": "[REDACTED]"}`},
		{"{'error': {'message': 'bad', 'api_key': 'abc123def'}}", "{'error': {'message': 'bad', 'api_key': '[REDACTED]'}}"},
		{"http://10.2.3.4:8000/v1/chat/completions?api_key=abc&user=bob", "http://10.2.3.4:8000/v1/chat/completions?api_key=[REDACTED]&user=bob"},
		{"redis://:s3cr3tpass@redis:6379 refused", "[REDACTED]@redis:6379 refused"},
		{"The requested URL /v1/chat/completions was not found", "The requested URL /v1/chat/completions was not found"},
		{"Cannot connect to host vllm-0.llm.svc:8000/v1/chat/completions", "Cannot connect to host vllm-0.llm.svc:8000/v1/chat/completions"},
		{"Invalid bearer token. Bearer token is missing or malformed", "Invalid bearer token. Bearer token is missing or malformed"},
		{"Basic plan limit reached", "Basic plan limit reached"},
		{"Unexpected token: '<' at position 0", "Unexpected token: '<' at position 0"},
		{"auth: failed for user bob", "auth: failed for user bob"},
		{"Authorization: Token abc123def456", "Authorization: [REDACTED]"},
		{"Authorization: ApiKey abc123def", "Authorization: [REDACTED]"},
		{`password="my secret pass" rejected`, `password="[REDACTED]" rejected`},
		{"Cookie: session=abcd1234; csrftoken=zzz999; theme=dark", "Cookie: [REDACTED]"},
		{"api_key=abc rejected", "api_key=[REDACTED] rejected"},
		{"litellm.AuthenticationError: AuthenticationError: OpenAIException - Incorrect API key", "litellm.AuthenticationError: AuthenticationError: OpenAIException - Incorrect API key"},
		{"Unauthorized: missing Authorization header", "Unauthorized: missing Authorization header"},
		{"AuthorizationError: forbidden for model gpt-4o", "AuthorizationError: forbidden for model gpt-4o"},
		{"KeyError: 'usage'", "KeyError: 'usage'"},
		{"Missing required key: messages", "Missing required key: messages"},
		{"invalid key: 'top_k' is not allowed", "invalid key: 'top_k' is not allowed"},
		{"token_count: 5000 exceeds max_token_limit=4096", "token_count: 5000 exceeds max_token_limit=4096"},
		{"db_password=hunter", "db_password=[REDACTED]"},
		{"redis_password: letmein", "redis_password: [REDACTED]"},
		{"secret_key: abc", "secret_key: [REDACTED]"},
		{"aws_secret_access_key=abcdefgh", "aws_secret_access_key=[REDACTED]"},
		{"OPENAI_API_KEY=changeme", "OPENAI_API_KEY=[REDACTED]"},
		{"client_secret_value=foo", "client_secret_value=[REDACTED]"},
		{`"private_key": "abcdef"`, `"private_key": "[REDACTED]"`},
		{`"access_token": "letmein", "auth_token": "hunter"`, `"access_token": "[REDACTED]", "auth_token": "[REDACTED]"`},
		{"access_token=12345 expired", "access_token=12345 expired"},
		{`password: "abc`, `password: "[REDACTED]`},
		{"Unknown key: max_completion_tokens", "Unknown key: max_completion_tokens"},
		{"invalid key: 'presence_penalty'", "invalid key: 'presence_penalty'"},
		{"x-api-key: shortkey123", "x-api-key: [REDACTED]"},
		{"key AIzaSyA-1234567890abcdefghijklmnopqrstu was revoked", "key [REDACTED] was revoked"},
		{"token 0123456789abcdefABCDEF0123 expired", "token [REDACTED] expired"},
	} {
		if got := RedactText(c.text, "the-target-token"); got != c.want {
			t.Errorf("RedactText(%q)\n got %q\nwant %q", c.text, got, c.want)
		}
	}
}
