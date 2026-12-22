package target

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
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
		{"literal URL without a password", "DATABASE_URL", "postgres://db:5432/x", false, false},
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
		"--proxy", "http://" + RedactedPlaceholder + "@proxy:3128",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("RedactArgs =\n %q\nwant\n %q", got, want)
	}
}

// TestRedactArgsForms covers each form a credential takes among args.
func TestRedactArgsForms(t *testing.T) {
	args := []string{
		"example/model-8b", "--hf-token", "abc", "--otlp-traces-endpoint=https://u:p@h/x", "--api-key=x", "--api-key", "x", "--max-num-batched-tokens=8192", "--tokenizer=t", "--port=8000",
		"redis://:pw@cache:6379", "https://tok@git.example/x",
		"--header", "Authorization: Bearer abc", "--env", "OPENAI_API_KEY=abc", "DB_PASS=abc", "--requirepass", "abc", `--config={"api_key": "abc", "port": 1}`,
		"vllm serve m --api-key abc --max-num-seqs 8",
	}
	want := []string{
		"example/model-8b", "--hf-token", "[REDACTED]", "--otlp-traces-endpoint=https://[REDACTED]@h/x", "--api-key=[REDACTED]", "--api-key", "[REDACTED]", "--max-num-batched-tokens=8192", "--tokenizer=t", "--port=8000",
		"redis://[REDACTED]@cache:6379", "https://[REDACTED]@git.example/x",
		"--header", "Authorization: [REDACTED]", "--env", "OPENAI_API_KEY=[REDACTED]", "DB_PASS=[REDACTED]", "--requirepass", "[REDACTED]", `--config={"api_key": "[REDACTED]", "port": 1}`,
		"vllm serve m --api-key [REDACTED] --max-num-seqs 8",
	}
	if got := RedactArgs(args); !slices.Equal(got, want) {
		t.Errorf("RedactArgs = %q, want %q", got, want)
	}
}

// TestRedactArgsInsideAScript: a container often starts its server from a shell,
// with the whole command line in one argument.
func TestRedactArgsInsideAScript(t *testing.T) {
	const key = "sentinel-secret"
	for _, script := range []string{
		"vllm serve m --api-key " + key + " --max-num-seqs 256",
		"vllm serve m --api-key=" + key + " --max-num-seqs 256",
		`vllm serve m --api-key "` + key + ` with spaces" --max-num-seqs 256`,
		"vllm serve m \\\n  --api-key \\\n  " + key + " \\\n  --max-num-seqs 256",
		"--enable-metrics --api-key " + key + " --max-num-seqs 256",
		"export HF_TOKEN=" + key + "; vllm serve m --max-num-seqs 256",
		`vllm serve m --api-key "a\"` + key + `" --max-num-seqs 256`,
		"vllm serve m --api-key $'" + key + "' --max-num-seqs 256",
		`vllm serve m --token = "` + key + `" --max-num-seqs 256`,
		`sh -c "vllm serve m --api-key \"` + key + `\"" && vllm serve m --max-num-seqs 256`,
		"export HF_TOKEN=$'" + key + "' && vllm serve m --max-num-seqs 256",
		"curl -HX-Api-Key:" + key + " x && vllm serve m --max-num-seqs 256",
		"PASSWORD=ab}" + key + " vllm serve m --max-num-seqs 256",
		"curl --cookie session=" + key + " x && vllm serve m --max-num-seqs 256",
		// Plain words, which a name that only holds a credential hides too.
		"LITELLM_MASTER_KEY=sentinel-secret REDIS_AUTH=sentinel-secret TOKEN=sentinel-secret vllm serve m --max-num-seqs 256",
		"serve --passphrase " + key + " --max-num-seqs 256",
		"export OPENAI_API_KEYS=one," + key + "; vllm serve m --max-num-seqs 256",
		`python -c "os.environ['HF_TOKEN'] = '` + key + `'" && vllm serve m --max-num-seqs 256`,
		`sh -c "echo {\"api_key\": \"` + key + `\"}" && vllm serve m --max-num-seqs 256`,
		"login hf_AbCdEfGhIjKlMnOpQrStUv && login ghp_AbCdEfGhIjKlMnOpQrStUv0123456789 && vllm serve m --max-num-seqs 256",
		"git clone https://" + key + "@git.example/x && vllm serve m --max-num-seqs 256",
	} {
		got := RedactArgs([]string{script})[0]
		if strings.Contains(got, key) || !strings.Contains(got, RedactedPlaceholder) {
			t.Errorf("RedactArgs(%q) = %q, want the credential replaced", script, got)
		}
		if !strings.HasSuffix(got, "--max-num-seqs 256") {
			t.Errorf("RedactArgs(%q) = %q, want the knobs kept", script, got)
		}
	}
}

// TestRedactArgsKeepsWhatIsNoCredential: the knobs and the model are read from
// the stored args.
func TestRedactArgsKeepsWhatIsNoCredential(t *testing.T) {
	args := []string{
		"/models/hub/models--org--name/snapshots/0a1b2c3d4e5f60718293a4b5c6d7e8f901234567",
		"--revision", "0a1b2c3d4e5f60718293a4b5c6d7e8f901234567",
		"--device", "GPU-3f2b8c1e-9a4d-4e7b-8c2f-1a2b3c4d5e6f",
		`--hf-overrides={"pad_token_id": 0, "max_tokens": 64}`,
		"lmcache server --max-local-disk-size 50 --disk-size 20 --port 8091",
		"org/task-monkey-7b", "--lora-modules", "sql=org/sql-lora",
	}
	if got := RedactArgs(args); !slices.Equal(got, args) {
		t.Errorf("RedactArgs changed harmless args:\n %q\nwant\n %q", got, args)
	}
}

// A switch whose name reads as secret has no value, so what follows it stays.
func TestRedactArgsNeverTakesTheNextFlagForAValue(t *testing.T) {
	args := []string{"--return-tokens-as-token-ids", "--no-auth", "--max-num-seqs", "256", "--auth", "-O", "x", "--ssl-keyfile", "/certs/tls1.key"}
	if got := RedactArgs(args); !slices.Equal(got, args) {
		t.Errorf("RedactArgs = %q, want them unchanged", got)
	}
	key := []string{"--api-key", "-Ab3dEf", "--api-key", "--Ab3dEf"}
	if got, want := RedactArgs(key), []string{"--api-key", RedactedPlaceholder, "--api-key", RedactedPlaceholder}; !slices.Equal(got, want) {
		t.Errorf("RedactArgs = %q, want a key that starts with a dash hidden: %q", got, want)
	}
}

// The KV connector is read from the stored args, beside a URL with credentials.
func TestRedactArgsKeepsTheKVConnector(t *testing.T) {
	config := `{"kv_connector":"LMCacheConnectorV1","kv_role":"kv_both","kv_connector_extra_config":{"remote_url":"redis://user:sentinel-secret@cache:6379"}}`
	for _, args := range [][]string{{"m", "--kv-transfer-config", config}, {"m", "--kv-transfer-config=" + config}} {
		got := RedactArgs(args)
		if strings.Contains(strings.Join(got, " "), "sentinel-secret") {
			t.Errorf("the password survived: %q", got)
		}
		if KVOffloadFromArgs(got) == nil {
			t.Errorf("no connector in %q", got)
		}
	}
}

// Values without quotes, in JSON given as an argument or inside a script, leave
// a document that the knobs can still be read from.
func TestRedactArgsLeavesInlineJSONReadable(t *testing.T) {
	for field, want := range map[string]string{
		`"use_auth":false`:                                 `"use_auth":false`,
		`"api_key":null`:                                   `"api_key":null`,
		`"password":12345`:                                 `"password":"[REDACTED]"`,
		`"api_keys":["sentinel-secret"]`:                   `"api_keys":"[REDACTED]"`,
		`"keys":[["sentinel-secret"],["sentinel-secret"]]`: `"keys":"[REDACTED]"`,
		`"keys":["sentinel]-secret", "b"],"a":1`:           `"keys":"[REDACTED]","a":1`,
		`"secret":{"name":"x","port":1}`:                   `"secret":{"name":"x","port":1}`,
		`"stop_token_ids":[1,2]`:                           `"stop_token_ids":[1,2]`,
		`"api_key":"sentinel-secret}","a":1`:               `"api_key":"[REDACTED]","a":1`,
	} {
		document := `{"kv_connector":"LMCacheConnectorV1","kv_role":"kv_both","kv_connector_extra_config":{%s}}`
		config, wantConfig := fmt.Sprintf(document, field), fmt.Sprintf(document, want)
		got := RedactArgs([]string{"m", "--kv-transfer-config", config})
		if got[2] != wantConfig || !json.Valid([]byte(got[2])) || KVOffloadFromArgs(got) == nil {
			t.Errorf("RedactArgs(%s) = %s, want %s", config, got[2], wantConfig)
		}
		if script := RedactArgs([]string{"vllm serve m --kv-transfer-config '" + config + "' --port 1"})[0]; !strings.Contains(script, wantConfig+"' --port 1") {
			t.Errorf("in a script: %s, want %s", script, wantConfig)
		}
	}
}

// A server's whole answer goes through these rules, so their time must grow with
// its length and no faster.
func TestRedactTextIsLinear(t *testing.T) {
	const size, limit = 1 << 18, 10 * time.Second // 256 KiB: a tenth of a second, or minutes when quadratic
	for _, shape := range []string{
		`"a_key":[ `, `\"a_key\":[ `, `"a_key":[1] `, `"x_key_y":[ `, `"a_key":["`, `api_key="`, `api_key="\`, "--api-key ", "--api-key \"", "pass", "a",
	} {
		started := time.Now()
		for _, end := range []string{"", "]"} {
			RedactText(strings.Repeat(shape, size/len(shape)) + end)
		}
		if took := time.Since(started); took > limit {
			t.Errorf("%q repeated took %s", shape, took)
		}
	}
}

// Every flag of the servers' catalogs whose name reads as secret is judged here
// or in harmlessFlags, so a catalog update cannot hide a knob or keep a key
// without someone deciding it.
func TestEverySecretLookingCatalogFlagIsJudged(t *testing.T) {
	secret := map[string]bool{"--api-key": true, "--admin-api-key": true, "--hf-token": true, "--ssl-keyfile-password": true, "--api-key-file": true, "--http-api-key-file": true}
	vllm, err := readVLLMCatalog()
	if err != nil {
		t.Fatal(err)
	}
	sglang, err := readSGLangCatalog()
	if err != nil {
		t.Fatal(err)
	}
	lmcache, err := readLMCacheCatalog()
	if err != nil {
		t.Fatal(err)
	}
	flags := slices.Concat(sglang.OtherFlags, lmcache.OtherFlags)
	for _, flag := range slices.Concat(vllm.Flags, sglang.Flags, lmcache.Flags) {
		flags = append(append(flags, flag.Flag), flag.NegativeFlags...)
	}
	for _, flag := range flags {
		if isSecretFlag(flag) && !secret[flag] {
			t.Errorf("%s reads as secret: list it in harmlessFlags, or here when it is", flag)
		}
	}
}

func TestRedactEnvReadsCommandLinesInValues(t *testing.T) {
	for _, c := range []struct{ name, value, want string }{
		{"VLLM_ARGS", "--api-key sentinel-secret --max-num-seqs 256", "--api-key [REDACTED] --max-num-seqs 256"},
		{"SORT_BY", "cache_key", "cache_key"},
		{"DATABASE_URL", "postgres://user:sentinel-secret@db:5432/x", "postgres://[REDACTED]@db:5432/x"},
		{"EXTRA_ARGS", "--long-prefill-token-threshold 1024", "--long-prefill-token-threshold 1024"},
		{"NVIDIA_VISIBLE_DEVICES", "GPU-3f2b8c1e-9a4d-4e7b-8c2f-1a2b3c4d5e6f", "GPU-3f2b8c1e-9a4d-4e7b-8c2f-1a2b3c4d5e6f"},
	} {
		if entry := RedactEnv(c.name, c.value, false); entry.IsRedacted || *entry.Value != c.want {
			t.Errorf("RedactEnv(%s, %q) = %+v, want %q", c.name, c.value, entry, c.want)
		}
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
		{"--api-key hunter2 is not accepted", "--api-key [REDACTED] is not accepted"},
		{"no space left for disk-tier", "no space left for disk-tier"},
		{"key AKIAIOSFODNN7EXAMPLE", "key [REDACTED]"},
		{"secret wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY rejected", "secret [REDACTED] rejected"},
		{"upstream https://user:hunter2@proxy.example/v1?api_key=abc123def failed", "upstream https://[REDACTED]@proxy.example/v1?api_key=[REDACTED] failed"},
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
		{"redis://:s3cr3tpass@redis:6379 refused", "redis://[REDACTED]@redis:6379 refused"},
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
