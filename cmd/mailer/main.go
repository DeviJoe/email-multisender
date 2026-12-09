package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/DeviJoe/email-multisender/internal/content"
	"github.com/DeviJoe/email-multisender/internal/outbound"
	"github.com/DeviJoe/email-multisender/internal/store"
	"github.com/DeviJoe/email-multisender/internal/web"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/term"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		slog.Error("mailer", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		args = []string{"serve"}
	}
	switch args[0] {
	case "health":
		client := &http.Client{Timeout: 3 * time.Second}
		probe, err := client.Get("http://127.0.0.1:8080/healthz")
		if err != nil {
			return err
		}
		defer probe.Body.Close()
		if probe.StatusCode != http.StatusNoContent {
			return fmt.Errorf("health check: HTTP %d", probe.StatusCode)
		}
		return nil
	case "serve", "worker", "migrate", "create-user", "replay-postbox-statistics":
	default:
		return errors.New("команды: serve, worker, migrate, create-user <логин>, replay-postbox-statistics <шлюз>")
	}

	start, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cfg, err := pgxpool.ParseConfig(os.Getenv("DATABASE_URL"))
	if err != nil || os.Getenv("DATABASE_URL") == "" {
		return errors.New("не задан или некорректен DATABASE_URL")
	}
	cfg.MaxConns = 12
	db, err := pgxpool.NewWithConfig(start, cfg)
	if err != nil {
		return err
	}
	defer db.Close()
	storage := store.Store{DB: db}
	if err := storage.Migrate(start); err != nil {
		return err
	}
	switch args[0] {
	case "migrate":
		return nil
	case "create-user":
		return createUser(ctx, storage, args[1:])
	case "replay-postbox-statistics":
		return replayPostboxStatistics(ctx, storage, args[1:])
	}

	storage.ImagesConfig, err = configuredImageStorage()
	if err != nil {
		return err
	}

	mode := env("MAIL_MODE", "test")
	streamName := os.Getenv("YDS_STREAM")
	if mode != "test" && mode != "postbox" {
		return errors.New("MAIL_MODE должен быть test или postbox")
	}
	baseURL, err := configuredPublicURL()
	if err != nil {
		return err
	}
	pacing, err := configuredPacing()
	if err != nil {
		return err
	}
	if args[0] == "worker" {
		pacing.Store = storage
		return runWorker(ctx, pacing, mode, streamName, baseURL)
	}

	senders, err := configuredSenders()
	if err != nil {
		return err
	}
	smtpConfig, err := configuredSMTPConnection()
	if err != nil {
		return err
	}
	secure, err := strconv.ParseBool(env("COOKIE_SECURE", "false"))
	if err != nil {
		return errors.New("COOKIE_SECURE должен быть true или false")
	}
	location, err := time.LoadLocation(env("TIME_ZONE", "Europe/Moscow"))
	if err != nil {
		return err
	}
	cache, err := redis.ParseURL(env("REDIS_URL", "redis://redis:6379/0"))
	if err != nil {
		return errors.New("некорректный REDIS_URL")
	}
	redisClient := redis.NewClient(cache)
	defer redisClient.Close()
	smtpGateway := web.GatewayConfig{
		Addresses: smtpConfig.Addresses, Configuration: smtpConfig.Configuration,
		TrackingEnabled: os.Getenv("SMTP_YDS_STREAM") != "",
	}
	if smtpConfig.Host != "" {
		smtpGateway.Endpoint = net.JoinHostPort(smtpConfig.Host, strconv.Itoa(smtpConfig.Port))
		smtpGateway.Encryption = "STARTTLS"
		if smtpConfig.Port == outbound.SMTPSPort {
			smtpGateway.Encryption = "TLS"
		}
	}
	settingsCipher, swaggerEnabled, metricsEnabled, err := adminSettings()
	if err != nil {
		return err
	}
	app := web.App{
		Store: storage, Redis: redisClient, Mode: mode,
		Postbox: web.GatewayConfig{
			Endpoint: outbound.PostboxEndpoint, Encryption: "HTTPS", Addresses: senders,
			Configuration: os.Getenv("POSTBOX_CONFIGURATION"), TrackingEnabled: streamName != "",
		},
		SMTP: smtpGateway, SecureCookie: secure, Location: location,
		PublicBaseURL: baseURL, BatchSize: pacing.BatchSize, SendInterval: pacing.Interval, BatchPause: pacing.Pause,
		SettingsCipher: settingsCipher, SwaggerEnabled: swaggerEnabled, MetricsEnabled: metricsEnabled,
	}
	handler := app.Handler()
	if metricsEnabled {
		server, err := startMetrics(app.MetricsHandler())
		if err != nil {
			return err
		}
		defer server.Close()
	}
	return serve(ctx, handler)
}

func serve(ctx context.Context, handler http.Handler) error {
	server := &http.Server{
		Addr: ":8080", Handler: handler, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
	}
	done := make(chan error, 1)
	go func() { done <- server.ListenAndServe() }()
	slog.Info("web server listening", "address", server.Addr)
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return server.Shutdown(shutdown)
	}
}

func configuredPublicURL() (string, error) {
	value := strings.TrimSpace(os.Getenv("PUBLIC_BASE_URL"))
	if value == "" {
		return "", nil
	}
	parsed, err := url.Parse(value)
	if err != nil || len(value) > 400 || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil ||
		(parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", errors.New("PUBLIC_BASE_URL должен быть публичным HTTPS-адресом портала без пути")
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

func configuredPacing() (outbound.Worker, error) {
	size, err := strconv.Atoi(env("BATCH_SIZE", "20"))
	if err != nil || size < 1 || size > 10000 {
		return outbound.Worker{}, errors.New("BATCH_SIZE должен быть целым числом от 1 до 10 000")
	}
	interval, err := time.ParseDuration(env("SEND_INTERVAL", "1100ms"))
	if err != nil || interval < time.Millisecond || interval > time.Hour {
		return outbound.Worker{}, errors.New("SEND_INTERVAL должен быть от 1ms до 1h")
	}
	pause, err := time.ParseDuration(env("BATCH_PAUSE", "15s"))
	if err != nil || pause < 0 || pause > 24*time.Hour {
		return outbound.Worker{}, errors.New("BATCH_PAUSE должен быть от 0s до 24h")
	}

	return outbound.Worker{Interval: interval, Pause: pause, BatchSize: size}, nil
}

func runWorker(ctx context.Context, worker outbound.Worker, mode, streamName, baseURL string) error {
	worker.Mode = mode
	worker.Sender = outbound.TestSender{}

	var running sync.WaitGroup
	if mode == "postbox" {
		key, secret := os.Getenv("YC_ACCESS_KEY_ID"), os.Getenv("YC_SECRET_ACCESS_KEY")
		if key == "" || secret == "" {
			return errors.New("для MAIL_MODE=postbox задайте YC_ACCESS_KEY_ID и YC_SECRET_ACCESS_KEY")
		}
		client := outbound.NewClient(key, secret)
		gateways := outbound.Gateways{
			store.GatewayDevijoe: outbound.Postbox{Client: client, Endpoint: outbound.PostboxEndpoint, Configuration: os.Getenv("POSTBOX_CONFIGURATION"), PublicBaseURL: baseURL},
		}
		smtpSender, err := configuredSMTP(baseURL)
		if err != nil {
			return err
		}
		if smtpSender != nil {
			gateways[store.GatewayKotz1k] = smtpSender
		}
		worker.Sender = gateways
		smtpStreamName := os.Getenv("SMTP_YDS_STREAM")
		smtpClient := client
		if smtpStreamName != "" && smtpStreamName != streamName {
			smtpClient, err = configuredSMTPStreamClient(client)
			if err != nil {
				return err
			}
		}
		readStream := func(name string, credentials *outbound.Client) {
			stream := outbound.Stream{Client: credentials, Store: worker.Store, Endpoint: outbound.StreamEndpoint, Name: name}
			running.Go(func() { stream.Run(ctx) })
		}
		if streamName != "" {
			readStream(streamName, client)
		}
		if smtpSender != nil && smtpStreamName != "" && smtpStreamName != streamName {
			readStream(smtpStreamName, smtpClient)
		}
	}
	if worker.Store.ImagesConfig.HasExternalBackend() {
		running.Go(func() { cleanupImages(ctx, worker.Store) })
	}
	slog.Info("send worker started", "mode", mode, "batch_size", worker.BatchSize, "send_interval", worker.Interval, "batch_pause", worker.Pause)
	worker.Run(ctx)
	running.Wait()
	return nil
}

func configuredSMTPStreamClient(fallback *outbound.Client) (*outbound.Client, error) {
	key, secret := os.Getenv("SMTP_YDS_ACCESS_KEY_ID"), os.Getenv("SMTP_YDS_SECRET_ACCESS_KEY")
	if (key == "") != (secret == "") {
		return nil, errors.New("укажите обе переменные SMTP_YDS_ACCESS_KEY_ID и SMTP_YDS_SECRET_ACCESS_KEY")
	}
	if key == "" {
		return fallback, nil
	}
	return outbound.NewClient(key, secret), nil
}

func replayPostboxStatistics(ctx context.Context, storage store.Store, args []string) error {
	if len(args) != 1 || (args[0] != store.GatewayDevijoe && args[0] != store.GatewayKotz1k) {
		return errors.New("укажите шлюз devijoe или kotz1k")
	}
	key, secret := os.Getenv("YC_ACCESS_KEY_ID"), os.Getenv("YC_SECRET_ACCESS_KEY")
	stream := outbound.Stream{Client: outbound.NewClient(key, secret), Store: storage, Endpoint: outbound.StreamEndpoint, Name: os.Getenv("YDS_STREAM")}
	if args[0] == store.GatewayKotz1k {
		stream.Name = os.Getenv("SMTP_YDS_STREAM")
		var err error
		stream.Client, err = configuredSMTPStreamClient(stream.Client)
		if err != nil {
			return err
		}
	}
	if stream.Name == "" || !stream.Client.Credentials.HasKeys() {
		return errors.New("для шлюза требуется настроенный поток Data Streams и ключи чтения")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	counts, err := stream.ReplayActivity(ctx)
	slog.Info("Postbox statistics replay", "gateway", args[0], "notifications", counts)
	return err
}

func createUser(ctx context.Context, storage store.Store, args []string) error {
	if len(args) != 1 || !content.ValidUsername(args[0]) {
		return errors.New("укажите логин из 3–64 символов: латинские строчные буквы, цифры, точка, дефис или подчёркивание")
	}
	var password []byte
	var err error
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, "Пароль (12–72 байта UTF-8): ")
		password, err = term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
	} else {
		var line string
		line, err = bufio.NewReader(io.LimitReader(os.Stdin, 75)).ReadString('\n')
		if errors.Is(err, io.EOF) {
			err = nil
		}
		password = []byte(strings.TrimRight(line, "\r\n"))
	}
	if err != nil {
		return err
	}
	if len(password) < 12 || len(password) > 72 {
		return errors.New("пароль должен содержать от 12 до 72 байт UTF-8")
	}
	hash, err := bcrypt.GenerateFromPassword(password, 12)
	clear(password)
	if err != nil {
		return err
	}
	save, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := storage.CreateAccount(save, args[0], string(hash)); err != nil {
		return err
	}
	fmt.Printf("Учётная запись %s создана.\n", args[0])
	return nil
}

func configuredSenders() ([]string, error) {
	if value := strings.TrimSpace(os.Getenv("SENDER_ADDRESSES")); value != "" {
		addresses, err := content.Addresses(value)
		if err != nil {
			return nil, fmt.Errorf("SENDER_ADDRESSES: %w", err)
		}
		if len(addresses) == 0 {
			return nil, errors.New("SENDER_ADDRESSES должен содержать хотя бы один почтовый адрес")
		}
		return addresses, nil
	}
	sender := env("SENDER_ADDRESS", "mail@vrnctf.ru")
	addresses, err := content.Addresses(sender)
	if err != nil || len(addresses) != 1 || addresses[0] != sender {
		return nil, errors.New("SENDER_ADDRESS должен содержать один почтовый адрес")
	}
	return addresses, nil
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
