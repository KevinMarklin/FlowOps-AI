package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"flowops-ai/internal/database"
	"flowops-ai/internal/platformadmin"
)

func main() {
	loadDotEnv(".env")
	if len(os.Args) < 2 {
		printUsage(os.Stderr)
		os.Exit(2)
	}
	sub := strings.TrimSpace(os.Args[1])
	if sub == "-h" || sub == "--help" || sub == "help" {
		printUsage(os.Stdout)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	databaseURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if databaseURL == "" {
		databaseURL = "postgres://postgres:secret@127.0.0.1:5433/flowops?sslmode=disable"
	}
	pool, err := database.NewPool(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: connect database: %v\n", err)
		os.Exit(1)
	}
	defer pool.Close()

	if err := database.Migrate(ctx, pool); err != nil {
		fmt.Fprintf(os.Stderr, "error: migrate database: %v\n", err)
		os.Exit(1)
	}

	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, platformadmin.NewPGStore(pool)); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "FlowOps Platform SuperAdmin CLI (server-only management)")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Usage:")
	fmt.Fprintln(w, "  platform-admin create --email <email> [--password <pass> | --password-stdin] [--issuer <name>]")
	fmt.Fprintln(w, "  platform-admin disable --email <email>")
	fmt.Fprintln(w, "  platform-admin reset-totp --email <email> [--issuer <name>]")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Environment:")
	fmt.Fprintln(w, "  DATABASE_URL                PostgreSQL connection string")
	fmt.Fprintln(w, "  FLOWOPS_MASTER_SECRET_KEY   AES-256-GCM key for encrypting TOTP secrets (falls back to FLOWOPS_1C_SECRET_KEY)")
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, store platformadmin.Store) error {
	if len(args) == 0 {
		printUsage(stderr)
		return errors.New("subcommand is required: create, disable, reset-totp")
	}
	cmd := strings.TrimSpace(args[0])
	switch cmd {
	case "create":
		return runCreate(ctx, args[1:], stdin, stdout, stderr, store)
	case "disable":
		return runDisable(ctx, args[1:], stdout, stderr, store)
	case "reset-totp":
		return runResetTOTP(ctx, args[1:], stdout, stderr, store)
	default:
		printUsage(stderr)
		return fmt.Errorf("unknown subcommand %q (expected create, disable, or reset-totp)", cmd)
	}
}

func runCreate(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, store platformadmin.Store) error {
	fs := flag.NewFlagSet("create", flag.ContinueOnError)
	fs.SetOutput(stderr)
	email := fs.String("email", "", "SuperAdmin email address")
	password := fs.String("password", "", "Password (12-72 bytes); prefer --password-stdin in production")
	passwordStdin := fs.Bool("password-stdin", false, "Read password from stdin (first line)")
	issuer := fs.String("issuer", platformadmin.DefaultTOTPIssuer, "TOTP issuer label")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*email) == "" {
		return errors.New("--email is required")
	}
	pw := *password
	if *passwordStdin {
		if pw != "" {
			return errors.New("cannot combine --password and --password-stdin")
		}
		reader := bufio.NewReader(stdin)
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("read password from stdin: %w", err)
		}
		pw = strings.TrimRight(line, "\r\n")
	}
	if pw == "" {
		pw = os.Getenv("FLOWOPS_PLATFORM_ADMIN_PASSWORD")
	}
	if pw == "" {
		return errors.New("password is required via --password-stdin, --password, or FLOWOPS_PLATFORM_ADMIN_PASSWORD")
	}

	admin, secret, uri, err := platformadmin.CreateAdminWithTOTP(ctx, store, *email, pw, *issuer)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Platform SuperAdmin created.\n")
	fmt.Fprintf(stdout, "ID:           %s\n", admin.ID)
	fmt.Fprintf(stdout, "Email:        %s\n", admin.Email)
	fmt.Fprintf(stdout, "TOTP Secret:  %s\n", secret)
	fmt.Fprintf(stdout, "TOTP URI:     %s\n", uri)
	fmt.Fprintf(stdout, "Note: Store the TOTP secret in your authenticator app now; it will not be shown again.\n")
	return nil
}

func runDisable(ctx context.Context, args []string, stdout, stderr io.Writer, store platformadmin.Store) error {
	fs := flag.NewFlagSet("disable", flag.ContinueOnError)
	fs.SetOutput(stderr)
	email := fs.String("email", "", "SuperAdmin email address")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*email) == "" {
		return errors.New("--email is required")
	}
	admin, err := platformadmin.DisableAdminAccount(ctx, store, *email)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Platform SuperAdmin disabled and all sessions revoked.\n")
	fmt.Fprintf(stdout, "ID:           %s\n", admin.ID)
	fmt.Fprintf(stdout, "Email:        %s\n", admin.Email)
	fmt.Fprintf(stdout, "Auth Version: %d\n", admin.AuthVersion)
	return nil
}

func runResetTOTP(ctx context.Context, args []string, stdout, stderr io.Writer, store platformadmin.Store) error {
	fs := flag.NewFlagSet("reset-totp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	email := fs.String("email", "", "SuperAdmin email address")
	issuer := fs.String("issuer", platformadmin.DefaultTOTPIssuer, "TOTP issuer label")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*email) == "" {
		return errors.New("--email is required")
	}
	admin, secret, uri, err := platformadmin.ResetAdminTOTPAccount(ctx, store, *email, *issuer)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Platform SuperAdmin TOTP reset and all sessions revoked.\n")
	fmt.Fprintf(stdout, "ID:           %s\n", admin.ID)
	fmt.Fprintf(stdout, "Email:        %s\n", admin.Email)
	fmt.Fprintf(stdout, "Auth Version: %d\n", admin.AuthVersion)
	fmt.Fprintf(stdout, "TOTP Secret:  %s\n", secret)
	fmt.Fprintf(stdout, "TOTP URI:     %s\n", uri)
	return nil
}

func loadDotEnv(path string) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.Trim(strings.TrimSpace(val), `"'`)
		if key != "" && os.Getenv(key) == "" {
			_ = os.Setenv(key, val)
		}
	}
}
