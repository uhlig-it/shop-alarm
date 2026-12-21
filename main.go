package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/uhlig-it/shop-alarm/internal/alarm"
	"github.com/uhlig-it/shop-alarm/internal/config"
	"github.com/uhlig-it/shop-alarm/internal/metrics"
)

var versionNumber = "0.5.0"

var (
	showVersion = flag.Bool("version", false, "Show the Application Version")
	help        = flag.Bool("help", false, "Displays this message")
	verbose     = flag.Bool("verbose", false, "Produce verbose output")
)

func main() {
	flag.Parse()

	if *help {
		flag.Usage()
		return
	}
	if *showVersion {
		fmt.Printf("v%s\n", versionNumber)
		return
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	level := slog.LevelInfo
	if *verbose || cfg.Verbose {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))

	mqtt.CRITICAL = log.New(os.Stderr, "CRITICAL ", 0)
	mqtt.ERROR = log.New(os.Stderr, "ERROR ", 0)
	mqtt.WARN = log.New(os.Stderr, "WARN ", 0)
	if level == slog.LevelDebug {
		mqtt.DEBUG = log.New(os.Stderr, "DEBUG ", 0)
	}

	opts := mqtt.NewClientOptions().
		AddBroker(cfg.BrokerURL).
		SetClientID(cfg.ClientID).
		SetCleanSession(false).
		SetAutoReconnect(true).
		SetConnectRetryInterval(5*time.Second).
		SetWill(cfg.TopicRoot+"/alarm/available", "offline", 1, true)
	if cfg.Username != "" {
		opts.SetUsername(cfg.Username)
		opts.SetPassword(cfg.Password)
	}

	// The engine is referenced from the connect handler, so it must be
	// created before the handler is wired up (paho copies the options).
	// The handler itself only runs after a successful (re)connect.
	recorder := metrics.NewRecorder()
	core := alarm.NewCore(cfg, nil, nil)
	var engine *alarm.Engine
	opts.SetOnConnectHandler(func(_ mqtt.Client) {
		slog.Info("connected to MQTT", "broker", cfg.BrokerURL)
		engine.Start()
	})

	client := mqtt.NewClient(opts)
	engine = alarm.NewEngine(cfg, client, core, recorder)
	core.SetSink(engine)

	if token := client.Connect(); token.Wait() && token.Error() != nil {
		slog.Error("could not connect to MQTT", "error", token.Error())
		os.Exit(1)
	}

	// Monitoring collectors (exporter folded into shop-alarm; the scrape
	// target is this process's /metrics endpoint).
	ctx := context.Background()
	if cfg.FrigateAPIURL != "" {
		recorder.StartStatsPoller(ctx, metrics.StatsOptions{
			BaseURL:       cfg.FrigateAPIURL,
			User:          cfg.FrigateAPIUser,
			Pass:          cfg.FrigateAPIPass,
			Camera:        cfg.FrigateCameraName,
			FailThreshold: cfg.StatsFailThreshold,
		}, cfg.StatsInterval)
	}

	go serveHealth(cfg.HealthAddr, recorder, core, cfg.CommandHTTPToken)

	slog.Info("shop-alarm started", "version", versionNumber, "topic_root", cfg.TopicRoot)
	select {}
}

func serveHealth(addr string, m *metrics.Recorder, core *alarm.Core, commandToken string) {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write([]byte(m.Render()))
	})
	mux.HandleFunc("/command", commandHandler(core, commandToken))
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	slog.Info("health endpoint listening", "addr", addr, "command_endpoint", commandToken != "")
	if err := srv.ListenAndServe(); err != nil {
		slog.Error("health server failed", "error", err)
	}
}

// commandHandler is the trusted local path for Home Assistant (ADR 0009). It
// accepts only the four alarm commands behind a bearer token, so a leaked
// MQTT credential cannot reach it. With no token configured the endpoint does
// not exist.
func commandHandler(core *alarm.Core, token string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if token == "" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		auth := r.Header.Get("Authorization")
		want := "Bearer " + token
		// Compare digests in constant time so the token length is not leaked.
		ah := sha256.Sum256([]byte(auth))
		wh := sha256.Sum256([]byte(want))
		if subtle.ConstantTimeCompare(ah[:], wh[:]) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var body struct {
			Action string `json:"action"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		switch body.Action {
		case alarm.CmdArmAway, alarm.CmdDisarm, alarm.CmdAck, alarm.CmdRearm:
		default:
			http.Error(w, "unsupported action", http.StatusBadRequest)
			return
		}
		core.CommandFrom(body.Action, "ha")
		w.WriteHeader(http.StatusNoContent)
	}
}
