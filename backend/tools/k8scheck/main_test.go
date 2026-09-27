package main

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

// parseDoc 把 YAML 文本解析为待校验对象（与 loadDocuments 同路径）。
func parseDoc(t *testing.T, name, content string) document {
	t.Helper()
	object := map[string]any{}
	if err := yaml.Unmarshal([]byte(content), &object); err != nil {
		t.Fatalf("解析夹具失败: %v", err)
	}
	return newDocument(name, object)
}

// TestEnvNamesOf 覆盖环境变量名提取的三个来源：env.name、secretKeyRef.key、ConfigMap data 键。
func TestEnvNamesOf(t *testing.T) {
	deployment := parseDoc(t, "deployment.yaml", `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: demo
spec:
  template:
    spec:
      containers:
        - name: app
          image: dgp-backend:dev
          env:
            - name: DGP_SERVER_MODE
              value: release
            - name: DGP_DATABASE_DSN
              valueFrom:
                secretKeyRef:
                  name: dgp-backend-secrets
                  key: DGP_DATABASE_DSN
`)
	configMap := parseDoc(t, "configmap.yaml", `
apiVersion: v1
kind: ConfigMap
metadata:
  name: demo-config
data:
  DGP_REDIS_ADDR: "dgp-redis:6379"
  not_a_dgp_var: "x"
`)
	names := append(envNamesOf(deployment), envNamesOf(configMap)...)
	want := map[string]bool{"DGP_SERVER_MODE": true, "DGP_DATABASE_DSN": true, "DGP_REDIS_ADDR": true}
	if len(names) != len(want) {
		t.Fatalf("提取到 %d 个变量，期望 %d 个: %v", len(names), len(want), names)
	}
	for _, name := range names {
		if !want[name] {
			t.Errorf("多提取了变量：%s", name)
		}
	}
}

// TestEnvNameCheckIsNotVacuous 证明环境变量校验真的会失败——用一个代码中不存在的变量名。
func TestEnvNameCheckIsNotVacuous(t *testing.T) {
	doc := parseDoc(t, "fixture.yaml", `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: demo
  labels:
    app.kubernetes.io/name: dgp-backend
spec:
  template:
    spec:
      containers:
        - name: backend
          image: dgp-backend:dev
          env:
            - name: DGP_NOT_A_REAL_KEY
              value: "1"
`)
	check := &checker{}
	checkEnvNames([]document{doc}, "../..", check)
	if check.failures == 0 {
		t.Fatal("拼错的变量名应被判定为失败（否则校验形同虚设）")
	}
}

// TestAgentEnvNamesAccepted 证明 Agent 侧变量名按 agent/dgp_agent/config.py 校验。
func TestAgentEnvNamesAccepted(t *testing.T) {
	doc := parseDoc(t, "agent.yaml", `
apiVersion: v1
kind: ConfigMap
metadata:
  name: dgp-agent-config
  labels:
    app.kubernetes.io/name: dgp-agent
data:
  DGP_AGENT_NAME: "resident-archive"
  DGP_HEARTBEAT_INTERVAL: "30"
  DGP_BACKEND_URL: "http://backend:8080"
`)
	check := &checker{}
	checkEnvNames([]document{doc}, "../..", check)
	if check.failures != 0 {
		t.Fatalf("Agent 侧合法变量被误判为失败：%d 项", check.failures)
	}
}

// TestReferencedSecrets 覆盖三种 Secret 引用形态（env / envFrom / volume）。
func TestReferencedSecrets(t *testing.T) {
	doc := parseDoc(t, "fixture.yaml", `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: demo
spec:
  template:
    spec:
      containers:
        - name: app
          image: dgp-backend:dev
          envFrom:
            - secretRef:
                name: dgp-envfrom
          env:
            - name: DGP_JWT_SECRET
              valueFrom:
                secretKeyRef:
                  name: dgp-backend-secrets
                  key: DGP_JWT_SECRET
      volumes:
        - name: tls
          secret:
            secretName: dgp-agent-tls
`)
	names := referencedSecrets([]document{doc})
	for _, want := range []string{"dgp-envfrom", "dgp-backend-secrets", "dgp-agent-tls"} {
		if _, ok := names[want]; !ok {
			t.Errorf("未提取到 Secret 引用：%s（实际 %v）", want, names)
		}
	}
	if len(names) != 3 {
		t.Errorf("提取到 %d 个 Secret，期望 3 个：%v", len(names), names)
	}
}

// TestSecretExampleCheckIsNotVacuous 证明"引用未登记"会失败。
func TestSecretExampleCheckIsNotVacuous(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "external"), 0o755); err != nil {
		t.Fatalf("建目录失败: %v", err)
	}
	example := `apiVersion: v1
kind: List
items:
  - apiVersion: v1
    kind: Secret
    metadata:
      name: registered-secret
    stringData:
      key: "CHANGE_ME"
`
	if err := os.WriteFile(filepath.Join(root, "external", "secret.example.yaml"), []byte(example), 0o600); err != nil {
		t.Fatalf("写夹具失败: %v", err)
	}
	doc := parseDoc(t, "fixture.yaml", `
apiVersion: v1
kind: Pod
metadata:
  name: demo
spec:
  containers:
    - name: app
      env:
        - name: X
          valueFrom:
            secretKeyRef:
              name: not-registered
              key: X
`)
	check := &checker{}
	checkSecretExamples(root, []document{doc}, check)
	if check.failures == 0 {
		t.Fatal("未登记的 Secret 引用应被判定为失败")
	}
}

// TestSplitImageAndThirdParty 覆盖镜像名解析与第三方镜像识别。
func TestSplitImageAndThirdParty(t *testing.T) {
	for image, want := range map[string][2]string{
		"dgp-backend:dev":          {"dgp-backend", "dev"},
		"registry.local/dgp:1.2.3": {"dgp", "1.2.3"},
		"dgp-frontend":             {"dgp-frontend", ""},
		"prom/prometheus:v2.54.1":  {"prometheus", "v2.54.1"},
		"grafana/grafana:11.2.0":   {"grafana", "11.2.0"},
	} {
		repository, tag := splitImage(image)
		if repository != want[0] || tag != want[1] {
			t.Errorf("splitImage(%q) = (%q,%q)，期望 (%q,%q)", image, repository, tag, want[0], want[1])
		}
	}
	if !isThirdPartyImage("prom/prometheus:v2.54.1") || isThirdPartyImage("dgp-backend:dev") {
		t.Error("第三方镜像识别不正确")
	}
}

// TestLifecycleCommandCheck 覆盖 preStop 命令校验：`-health-check` 后必须是 URL。
func TestLifecycleCommandCheck(t *testing.T) {
	bad := map[string]any{
		"lifecycle": map[string]any{
			"preStop": map[string]any{
				"exec": map[string]any{"command": []any{"/app/bin/server", "-health-check", "-config", "/app/configs/config.yaml"}},
			},
		},
	}
	if problems := checkLifecycleCommand("demo", "backend", bad); len(problems) == 0 {
		t.Fatal("把 -config 当 URL 的 preStop 命令应被判定为失败")
	}
	good := map[string]any{
		"lifecycle": map[string]any{
			"preStop": map[string]any{
				"exec": map[string]any{"command": []any{"/app/bin/server", "-health-check", "http://127.0.0.1:8080/readyz"}},
			},
		},
	}
	if problems := checkLifecycleCommand("demo", "backend", good); len(problems) != 0 {
		t.Fatalf("合法 preStop 命令被误判：%v", problems)
	}
}
