package secrets

import (
	"bytes"
	htmltemplate "html/template"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"text/template"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

type amPair struct {
	Name  string
	Value string
}

type amKV map[string]string

func (k amKV) SortedPairs() []amPair {
	names := make([]string, 0, len(k))
	for name := range k {
		names = append(names, name)
	}
	sort.Strings(names)
	pairs := make([]amPair, 0, len(names))
	for _, name := range names {
		pairs = append(pairs, amPair{Name: name, Value: k[name]})
	}
	return pairs
}

type amAlert struct {
	Status      string
	Labels      amKV
	Annotations amKV
	StartsAt    time.Time
	EndsAt      time.Time
}

type amAlerts []amAlert

func (as amAlerts) Firing() []amAlert {
	var out []amAlert
	for _, a := range as {
		if a.Status == "" || strings.EqualFold(a.Status, "firing") {
			out = append(out, a)
		}
	}
	return out
}

func (as amAlerts) Resolved() []amAlert {
	var out []amAlert
	for _, a := range as {
		if strings.EqualFold(a.Status, "resolved") {
			out = append(out, a)
		}
	}
	return out
}

type amData struct {
	Receiver          string
	Status            string
	Alerts            amAlerts
	CommonLabels      amKV
	CommonAnnotations amKV
	ExternalURL       string
}

func alertmanagerFuncMap(t *testing.T) htmltemplate.FuncMap {
	t.Helper()
	return htmltemplate.FuncMap{
		"toUpper":   strings.ToUpper,
		"toLower":   strings.ToLower,
		"title":     strings.Title, //nolint:staticcheck // matches Alertmanager template.DefaultFuncs
		"trimSpace": strings.TrimSpace,
		"join":      func(sep string, s []string) string { return strings.Join(s, sep) },
		"reReplaceAll": func(pattern, repl, text string) string {
			re := regexp.MustCompile(pattern)
			return re.ReplaceAllString(text, repl)
		},
		"tz": func(name string, ts time.Time) (time.Time, error) {
			loc, err := time.LoadLocation(name)
			if err != nil {
				return time.Time{}, err
			}
			return ts.In(loc), nil
		},
		"date": func(layout string, ts time.Time) string {
			return ts.Format(layout)
		},
		"since": func(ts time.Time) string {
			return time.Since(ts).String()
		},
		"safeHtml": func(s string) htmltemplate.HTML { return htmltemplate.HTML(s) },
	}
}

func loadTelegramTemplateSource(t *testing.T, root string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "spoke", "clusters", "main", "platform", "victoria-metrics.yaml"))
	if err != nil {
		t.Fatalf("read victoria-metrics.yaml: %v", err)
	}
	var doc struct {
		Spec struct {
			Source struct {
				Helm struct {
					ValuesObject struct {
						Alertmanager struct {
							TemplateFiles map[string]string `yaml:"templateFiles"`
						} `yaml:"alertmanager"`
					} `yaml:"valuesObject"`
				} `yaml:"helm"`
			} `yaml:"source"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse victoria-metrics.yaml: %v", err)
	}
	src := doc.Spec.Source.Helm.ValuesObject.Alertmanager.TemplateFiles["aitown-telegram.tmpl"]
	if strings.TrimSpace(src) == "" {
		t.Fatalf("alertmanager.templateFiles[aitown-telegram.tmpl] is missing or empty")
	}
	return src
}

func renderTelegramMessage(t *testing.T, tmpl *htmltemplate.Template, data amData) string {
	t.Helper()
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "aitown.telegram.message", data); err != nil {
		t.Fatalf("execute aitown.telegram.message: %v", err)
	}
	out := buf.String()
	for _, bad := range []string{"<no value>", "&lt;b&gt;", "&lt;/b&gt;", "&amp;amp;"} {
		if strings.Contains(out, bad) {
			t.Fatalf("rendered message contains escaped/invalid marker %q:\n%s", bad, out)
		}
	}
	return out
}

func TestAlertmanagerTelegramTemplateRendering(t *testing.T) {
	root := filepath.Join("..", "..")
	src := loadTelegramTemplateSource(t, root)

	// Alertmanager executes parse_mode=HTML templates via html/template (ExecuteHTMLString).
	tmpl, err := htmltemplate.New("aitown").Funcs(alertmanagerFuncMap(t)).Parse(src)
	if err != nil {
		t.Fatalf("parse aitown-telegram.tmpl: %v", err)
	}

	// 17:12 UTC = 14:12 BRT in America/Fortaleza (UTC-3 year-round).
	startUTC := time.Date(2026, 12, 15, 17, 12, 0, 0, time.UTC)

	t.Run("firing critical AI Town alert", func(t *testing.T) {
		msg := renderTelegramMessage(t, tmpl, amData{
			Status: "firing",
			CommonLabels: amKV{
				"alertname": "NodeDiskUsageCritical",
				"severity":  "critical",
				"node_role": "hub",
			},
			CommonAnnotations: amKV{
				"title":       "Disco em nível crítico (94%)",
				"component":   "Armazenamento",
				"summary":     "Ponto de montagem / no host hub (aitown-hub) atingiu 94%.",
				"impact":      "Bancos e container runtime podem falhar.",
				"action":      "Libere espaço imediatamente.",
				"command":     "df -h / && docker system prune -af",
				"description": "Acima de 92% há mais de 5 minutos.",
			},
			Alerts: amAlerts{{
				Status: "firing",
				Labels: amKV{
					"alertname":  "NodeDiskUsageCritical",
					"severity":   "critical",
					"node_role":  "hub",
					"instance":   "aitown-hub",
					"mountpoint": "/",
					"job":        "node-exporter",
				},
				Annotations: amKV{
					"title":       "Disco em nível crítico (94%)",
					"component":   "Armazenamento",
					"summary":     "Ponto de montagem / no host hub (aitown-hub) atingiu 94%.",
					"impact":      "Bancos e container runtime podem falhar.",
					"action":      "Libere espaço imediatamente.",
					"command":     "df -h / && docker system prune -af",
					"description": "Acima de 92% há mais de 5 minutos.",
				},
				StartsAt: startUTC,
			}},
		})

		for _, want := range []string{
			"🔴 <b>CRÍTICO</b> · Disco em nível crítico (94%)",
			"📍 <b>Alvo:</b> Hub · <code>/</code> (aitown-hub)",
			"📦 <b>Área:</b> Armazenamento",
			"⏱️ <b>Início:</b> 15/12 14:12 BRT",
			"📌 Ponto de montagem / no host hub (aitown-hub) atingiu 94%.",
			"⚡ <b>Impacto:</b>\nBancos e container runtime podem falhar.",
			"🛠️ <b>Próximo passo:</b>\nLibere espaço imediatamente.",
			"<blockquote expandable><b>Detalhes técnicos</b>",
			"<code>NodeDiskUsageCritical</code> (CRITICAL)",
			"<code>df -h / &amp;&amp; docker system prune -af</code>",
			`href="https://grafana.internal.example.com"`,
			"Abrir Grafana (Tailnet)",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("missing %q in critical message:\n%s", want, msg)
			}
		}
	})

	t.Run("firing warning multi-alert escapes HTML and caps at 5", func(t *testing.T) {
		var alerts amAlerts
		for i := range 10 {
			alerts = append(alerts, amAlert{
				Status: "firing",
				Labels: amKV{
					"alertname": "ForgeCIPodsCrashLooping",
					"severity":  "warning",
					"namespace": "forge",
					"pod":       "<pod>&\"test\"",
					"container": "app",
				},
				Annotations: amKV{
					"title":     "Pod reiniciando em <forge>&ci",
					"component": "Forge & CI",
					"summary":   "Pod <pod>&\"test\" reiniciou (" + string(rune('a'+i)) + ").",
					"impact":    "Instabilidade no <CI> & Forge.",
					"action":    "Ver logs.",
				},
				StartsAt: startUTC,
			})
		}
		msg := renderTelegramMessage(t, tmpl, amData{
			Status:       "firing",
			CommonLabels: amKV{"alertname": "ForgeCIPodsCrashLooping", "severity": "warning", "namespace": "forge"},
			CommonAnnotations: amKV{
				"title":     "Pod reiniciando em <forge>&ci",
				"component": "Forge & CI",
				"impact":    "Instabilidade no <CI> & Forge.",
				"action":    "Ver logs.",
			},
			Alerts: alerts,
		})

		if strings.Contains(msg, "<pod>") || strings.Contains(msg, "<CI>") || strings.Contains(msg, "<forge>") {
			t.Fatalf("unescaped dynamic HTML leaked into output:\n%s", msg)
		}
		for _, want := range []string{
			"🟡 <b>ATENÇÃO</b> · Pod reiniciando em &lt;forge&gt;&amp;ci (10 ativos)",
			"📍 <b>Alvo:</b> Spoke (K3s) · <code>forge/&lt;pod&gt;&amp;&#34;test&#34;</code> (app)",
			"📦 <b>Área:</b> Forge &amp; CI",
			"📌 <b>Ocorrências:</b>",
			"… e mais 5 alerta(s) neste grupo.",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("missing %q in multi-alert message:\n%s", want, msg)
			}
		}
		if utf8.RuneCountInString(msg) >= 4096 {
			t.Fatalf("message too long for Telegram: %d runes", utf8.RuneCountInString(msg))
		}
	})

	t.Run("firing chart default alert without custom annotations", func(t *testing.T) {
		msg := renderTelegramMessage(t, tmpl, amData{
			Status: "firing",
			CommonLabels: amKV{
				"alertname": "KubePodCrashLooping",
				"severity":  "warning",
				"namespace": "products",
				"pod":       "api-0",
			},
			Alerts: amAlerts{{
				Status: "firing",
				Labels: amKV{
					"alertname":  "KubePodCrashLooping",
					"severity":   "warning",
					"namespace":  "products",
					"pod":        "api-0",
					"prometheus": "monitoring/vm",
					"endpoint":   "http",
				},
				Annotations: amKV{
					"summary":     "Pod products/api-0 is in crash loop.",
					"description": "Container restarted 5 times in the last 10m.",
				},
				StartsAt: startUTC,
			}},
		})

		for _, want := range []string{
			"🟡 <b>ATENÇÃO</b> · KubePodCrashLooping",
			"📍 <b>Alvo:</b> Spoke (K3s) · <code>products/api-0</code>",
			"📦 <b>Área:</b> Kubernetes",
			"⚡ <b>Impacto:</b>\nContainer restarted 5 times in the last 10m.",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("missing %q in chart-default message:\n%s", want, msg)
			}
		}
		for _, unwanted := range []string{"🛠️ <b>Próximo passo:</b>", "• <b>Descrição:</b>", "• <b>prometheus:</b>"} {
			if strings.Contains(msg, unwanted) {
				t.Errorf("unexpected %q in chart-default message:\n%s", unwanted, msg)
			}
		}
	})

	t.Run("resolved alert duration formatting", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			dur      time.Duration
			wantDur  string
			wantSpan string
		}{
			{
				name:     "seconds",
				dur:      45 * time.Second,
				wantDur:  "45s",
				wantSpan: "(14:12 → 14:12 BRT · 15/12)",
			},
			{
				name:     "minutes",
				dur:      14 * time.Minute,
				wantDur:  "14m",
				wantSpan: "(14:12 → 14:26 BRT · 15/12)",
			},
			{
				name:     "exact hour",
				dur:      time.Hour,
				wantDur:  "1h",
				wantSpan: "(14:12 → 15:12 BRT · 15/12)",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				msg := renderTelegramMessage(t, tmpl, amData{
					Status: "resolved",
					CommonLabels: amKV{
						"alertname": "BackupStale",
						"severity":  "critical",
						"backup":    "hub",
					},
					Alerts: amAlerts{{
						Status: "resolved",
						Labels: amKV{
							"alertname": "BackupStale",
							"severity":  "critical",
							"backup":    "hub",
							"node_role": "hub",
						},
						Annotations: amKV{
							"title":   "Backup hub atrasado",
							"summary": "Backup hub regularizado.",
						},
						StartsAt: startUTC,
						EndsAt:   startUTC.Add(tc.dur),
					}},
				})

				for _, want := range []string{
					"🟢 <b>RESOLVIDO</b> · Backup hub atrasado",
					"📍 <b>Alvo:</b> Hub · <code>hub</code>",
					"⏱️ <b>Duração:</b> " + tc.wantDur + " " + tc.wantSpan,
					"📌 Backup hub regularizado.",
					"Abrir Grafana (Tailnet)",
				} {
					if !strings.Contains(msg, want) {
						t.Errorf("missing %q in resolved message:\n%s", want, msg)
					}
				}
				if strings.Contains(msg, "<blockquote expandable>") {
					t.Errorf("resolved alert should stay concise without <blockquote expandable>:\n%s", msg)
				}
			})
		}
	})

	t.Run("firing BackupJobFailed uses job target and strips kube-state-metrics scraper labels", func(t *testing.T) {
		msg := renderTelegramMessage(t, tmpl, amData{
			Status: "firing",
			CommonLabels: amKV{
				"alertname": "BackupJobFailed",
				"container": "kube-state-metrics",
				"endpoint":  "http",
				"instance":  "10.42.0.26:8080",
				"job":       "kube-state-metrics",
				"job_name":  "woodpecker-backup-29955045",
				"namespace": "ci",
				"pod":       "victoria-metrics-kube-state-metrics-64bc59d89c-vrnlw",
				"reason":    "BackoffLimitExceeded",
				"severity":  "critical",
			},
			Alerts: amAlerts{{
				Status: "firing",
				Labels: amKV{
					"alertname":  "BackupJobFailed",
					"alertgroup": "aitown-backups",
					"container":  "kube-state-metrics",
					"endpoint":   "http",
					"instance":   "10.42.0.26:8080",
					"job":        "kube-state-metrics",
					"job_name":   "woodpecker-backup-29955045",
					"namespace":  "ci",
					"pod":        "victoria-metrics-kube-state-metrics-64bc59d89c-vrnlw",
					"prometheus": "monitoring/vm",
					"reason":     "BackoffLimitExceeded",
					"service":    "victoria-metrics-kube-state-metrics",
					"severity":   "critical",
				},
				Annotations: amKV{
					"title":       "Job de backup falhou",
					"component":   "Backups",
					"summary":     "O Job ci/woodpecker-backup-29955045 falhou ao executar o backup.",
					"impact":      "A tentativa atual de backup não salvou dados no bucket R2.",
					"action":      "Verifique os logs de todos os containers do Job que falhou.",
					"command":     "kubectl -n ci logs job/woodpecker-backup-29955045 --all-containers",
					"description": "Falha registrada no status do Job Kubernetes de backup.",
				},
				StartsAt: startUTC,
			}},
		})

		for _, want := range []string{
			"🔴 <b>CRÍTICO</b> · Job de backup falhou",
			"📍 <b>Alvo:</b> Spoke (K3s) · <code>ci/woodpecker-backup-29955045</code>",
			"📦 <b>Área:</b> Backups",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("missing %q in BackupJobFailed message:\n%s", want, msg)
			}
		}
		if strings.Contains(msg, "victoria-metrics-kube-state-metrics") {
			t.Errorf("kube-state-metrics scraper pod leaked into BackupJobFailed message:\n%s", msg)
		}
	})

	t.Run("firing BackupStale on Spoke prioritizes backup over node-exporter pod", func(t *testing.T) {
		msg := renderTelegramMessage(t, tmpl, amData{
			Status: "firing",
			CommonLabels: amKV{
				"alertname": "BackupStale",
				"severity":  "critical",
				"node_role": "spoke",
				"backup":    "k3s",
			},
			Alerts: amAlerts{{
				Status: "firing",
				Labels: amKV{
					"alertname": "BackupStale",
					"severity":  "critical",
					"node_role": "spoke",
					"backup":    "k3s",
					"namespace": "monitoring-node",
					"pod":       "node-exporter-t8dj6",
					"container": "node-exporter",
				},
				Annotations: amKV{
					"title":     "Backup k3s atrasado",
					"component": "Backups",
					"summary":   "Backup k3s não conclui com sucesso há 27h.",
				},
				StartsAt: startUTC,
			}},
		})

		if !strings.Contains(msg, "📍 <b>Alvo:</b> Spoke · <code>k3s</code>") {
			t.Errorf("expected Spoke backup target in message:\n%s", msg)
		}
		if strings.Contains(msg, "📍 <b>Alvo:</b> Spoke · <code>monitoring-node/node-exporter-t8dj6</code>") {
			t.Errorf("node-exporter pod shadowed backup target:\n%s", msg)
		}
	})

	t.Run("firing ArgoAppDegraded prioritizes Argo CD app name over controller pod", func(t *testing.T) {
		msg := renderTelegramMessage(t, tmpl, amData{
			Status: "firing",
			CommonLabels: amKV{
				"alertname":     "ArgoAppDegraded",
				"severity":      "critical",
				"namespace":     "argocd",
				"name":          "platform-config",
				"pod":           "argocd-application-controller-0",
				"health_status": "Degraded",
			},
			Alerts: amAlerts{{
				Status: "firing",
				Labels: amKV{
					"alertname":     "ArgoAppDegraded",
					"severity":      "critical",
					"namespace":     "argocd",
					"name":          "platform-config",
					"pod":           "argocd-application-controller-0",
					"health_status": "Degraded",
				},
				Annotations: amKV{
					"title":     "App platform-config Degraded",
					"component": "GitOps (Argo CD)",
					"summary":   "Aplicação platform-config está com saúde Degraded há 15 minutos.",
				},
				StartsAt: startUTC,
			}},
		})

		if !strings.Contains(msg, "📍 <b>Alvo:</b> Spoke (K3s) · <code>argocd/platform-config</code>") {
			t.Errorf("expected argocd/platform-config target in message:\n%s", msg)
		}
	})
}

func TestAlertmanagerRulesHaveStructuredAnnotations(t *testing.T) {
	root := filepath.Join("..", "..")
	raw, err := os.ReadFile(filepath.Join(root, "spoke", "clusters", "main", "platform", "monitoring", "rules", "aitown-alerts.yaml"))
	if err != nil {
		t.Fatalf("read aitown-alerts.yaml: %v", err)
	}
	var doc struct {
		Spec struct {
			Groups []struct {
				Name  string `yaml:"name"`
				Rules []struct {
					Alert       string            `yaml:"alert"`
					Labels      map[string]string `yaml:"labels"`
					Annotations map[string]string `yaml:"annotations"`
				} `yaml:"rules"`
			} `yaml:"groups"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse aitown-alerts.yaml: %v", err)
	}
	if len(doc.Spec.Groups) == 0 {
		t.Fatal("aitown-alerts.yaml has no rule groups")
	}
	total := 0
	required := []string{"title", "component", "summary", "impact", "action", "command", "description"}
	vmalertFuncs := template.FuncMap{
		"humanize":           func(v any) string { return "1" },
		"humanize1024":       func(v any) string { return "1Ki" },
		"humanizeDuration":   func(v any) string { return "1h" },
		"humanizePercentage": func(v any) string { return "10%" },
		"toUpper":            strings.ToUpper,
		"toLower":            strings.ToLower,
		"title":              strings.Title, //nolint:staticcheck // matches Prometheus template funcs
		"reReplaceAll": func(pattern, repl, text string) string {
			return regexp.MustCompile(pattern).ReplaceAllString(text, repl)
		},
	}
	for _, grp := range doc.Spec.Groups {
		for _, rule := range grp.Rules {
			total++
			sev := rule.Labels["severity"]
			if sev != "critical" && sev != "warning" {
				t.Errorf("%s/%s: unexpected severity %q", grp.Name, rule.Alert, sev)
			}
			for _, key := range required {
				val := rule.Annotations[key]
				if strings.TrimSpace(val) == "" {
					t.Errorf("%s/%s: missing non-empty annotation %q", grp.Name, rule.Alert, key)
					continue
				}
				wrapped := "{{ $labels := .Labels }}{{ $value := .Value }}" + val
				if _, err := template.New(rule.Alert + ":" + key).Funcs(vmalertFuncs).Parse(wrapped); err != nil {
					t.Errorf("%s/%s annotation %q invalid vmalert template syntax: %v", grp.Name, rule.Alert, key, err)
				}
			}
		}
	}
	if total < 26 {
		t.Fatalf("expected at least 26 rules, got %d", total)
	}
}

func TestSpokeAlertmanagerExampleTemplateAndInhibit(t *testing.T) {
	root := filepath.Join("..", "..")
	raw, err := os.ReadFile(filepath.Join(root, "secrets", "examples", "spoke-alertmanager.example.yaml"))
	if err != nil {
		t.Fatalf("read spoke-alertmanager.example.yaml: %v", err)
	}
	if strings.Contains(string(raw), "example.com") {
		t.Fatal("spoke-alertmanager.example.yaml must never contain example.com (rejected by prepare.go)")
	}
	var sec struct {
		StringData map[string]string `yaml:"stringData"`
	}
	if err := yaml.Unmarshal(raw, &sec); err != nil {
		t.Fatalf("parse spoke-alertmanager.example.yaml: %v", err)
	}
	amRaw := sec.StringData["alertmanager.yaml"]
	for _, want := range []string{
		`123456789:replace-dedicated-alerting-bot-token`,
		`chat_id: -1001234567890`,
		`parse_mode: HTML`,
		`{{ template "aitown.telegram.message" . }}`,
		`HubMetricsMissing`,
		`NodeDiskUsageCritical`,
		`BackupNeverReported`,
		`BackupJobFailed`,
		`KubeJobFailed`,
	} {
		if !strings.Contains(amRaw, want) {
			t.Errorf("alertmanager.yaml missing %q", want)
		}
	}
}
