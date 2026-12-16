// Command rangka is the Rangka OS kernel: validate metadata, migrate the database, seed demo data, serve
// the REST/MCP API, and back up and restore an installation.
package main

import (
	"fmt"
	"os"
)

// Version is set at build time with -ldflags "-X main.Version=…".
var Version = "0.4.0-dev"

func usage() {
	fmt.Fprint(os.Stderr, `rangka — Rangka OS kernel

Usage:
  rangka validate --apps <dir> [--site <dir>] [--json] [app ...]
  rangka migrate  --apps <dir> [--site <dir>] --db <url> [--dry-run] [--allow-destructive] [--rollback n]
  rangka seed     --apps <dir> [--site <dir>] --db <url> [--fixtures <dir>] [--org kopi-senja]
  rangka test     --apps <dir> [--site <dir>] [--db <server url>] [--junit <file>] [--run <text>] [--timeout 10m] [-v] [unit ...]
    (runs the tests/<name>.rk of the installed modules, apps and the site, each on a throwaway database, contract 0137)
  rangka serve    --apps <dir> [--site <dir>] --db <url> [--addr :8080] [--web <dir>] [--dev-open [--today YYYY-MM-DD]] [--watch]
    (--watch: deploy target dev only; reloads the metadata when a file changes, keeps the last good one on errors, contract 0149)
  rangka backup   [--apps <dir>] [--site <dir>] --db <url> [--out file | --to s3 [--keep N] [--keep-days D]] [--org id] [--files dir]
  rangka backup list [--org id] [--json]
    (archives in the backup bucket, contract 0097)
  rangka restore  <file> | --s3 <archive name> --db <url> [--into dir] [--files dir]
  rangka files migrate --to s3|local --db <url> [--files-dir dir] [--org id] [--verify] [--delete-source]
    (moves attachments between the files dir and the S3 bucket; resumable, checksums verified, contract 0097)
  rangka user add <email> --org <id> --role <role> [--outlets a,b] [--record USR-001] [--name "..."] [--reset-password] [--create-org] [--db <url>]
  rangka user remove <email> --org <id> [--db <url>]
  rangka user unlock <email> [--ip <address>] [--db <url>]
    (clears a sign-in lock, contract 0099; --ip also clears that address's lock)
  rangka user two-factor-reset <email> [--db <url>]
    (removes an account's two-factor sign-in and ends its sessions, contract 0100)
    (the email may also be --email <e>; the password comes from RANGKA_USER_PASSWORD or --password, new accounts or --reset-password only)
  rangka ip-allowlist show|clear --org <id> [--role <role>] [--db <url>]
    (shows or removes an organisation's IP allowlist per role, so an owner locked out can sign in again, contract 0114)
  rangka numbering set <org> <series> <next> [--period 2026|2026-11] [--apps <dir>] [--site <dir>] [--db <url>]
    (once at go-live: continue the client's own numbering; never lowers a counter or reissues a name)
  rangka plan show|set <plan>|clear [--note "..."] [--apps <dir>] [--site <dir>] [--db <url>]
    (the tenant's plan, contract 0028: an operator's upgrade or downgrade; a downgrade deletes nothing)
  rangka scheduler pause --until <RFC3339> [--reason "..."] | resume | status [--json] [--db <url>]
    (pauses the scheduled flows and connector polls, at most 30 days; queued jobs still run, contract 0070)
  rangka sandbox create|reset|delete [--org <id>] [--fixtures <dir>] [--email <owner>] [--apps <dir>] [--site <dir>] [--db <url>]
    (the ruang coba, contract 0052: a sandbox org <org>-coba with demo data that sends nothing outside)
  rangka isolation show [--json] [--db <url>] | isolation move --to shared|schema|database [--force] [--apps <dir>] [--site <dir>] [--db <url>]
    (contract 0160: where each organisation's records live; move changes the mode with the kernel stopped)
  rangka install <name ...> [--offline] | install --allow-unsigned <dir|file.rkpkg> [--deploy-target dev|desktop]
  rangka install --adopt [--offline] | install --adopt --clean
    (contract 0004 §10: move unit folders equal to an official version into rangka.lock; --clean removes what is left)
  rangka upgrade [name ...] [--to <range>] [--offline]
  rangka uninstall <name ...>
    (package change sets, contract 0004: each stops at previewed and prints the Console link; the owner approves there, no --yes)
  rangka rollback
    (prints the last applied package change set and its Console link; the owner presses Kembalikan there)
  rangka purge <name> --confirm <name> | purge --changeset <id>
    (proposes dropping a detached package's data; --changeset: the operator applies an owner-approved purge after a verified backup)
  rangka packages list [--json] | verify [--refresh-signatures] | fetch [--all] [name@version ...] | gc [--all]
    (the package cache: list, re-verify, fetch from the index, remove what no lock of the last 20 package change sets needs)
  rangka package build <srcdir> [--out <dir>] | package sign <file.rkpkg> --key-file <file> --key-id <id>
    (for package authors: build an unsigned .rkpkg, sign it with an ed25519 key file readable only by its owner)
  rangka catalogue [--json] [--apps <dir>] [--site <dir>]
    (apps, modules and connectors with their state for the site; per app what it shares and adds, contract 0035)
  rangka translations missing [--json] [--strict] [--apps <dir>] [--site <dir>]
    (the labels of the installed apps and the site that have no English yet, contract 0125)
  rangka connector import-openapi <file|https-url> [--name x_<slug>] [--tags a,b] [--ops id,...] [--server <url>] [--max 25] [--list] [-o <dir>]
    (drafts a connector.rk from an OpenAPI 3.0/3.1 document, contract 0078; review it, then the owner tests it)
  rangka skills list|install|pack|check [--to <dir> | --harness claude|agents] [--out <file.zip>] [dir ...]
    (Rangka skills for AI agents, contract 0035: list, install into a harness's folder, pack the zip, lint)
  rangka connector new <name> [--auth token|oauth2|basic|hmac|none] [--category <group>] [-o <dir>]
  rangka connector test <dir> [<dir> ...] [--fixture <file>] [--auth <field>=<value>] [--json] [-q]
  rangka connector pack <dir> [-o <file.tar.gz>] | pack --verify <file.tar.gz>
    (connector SDK, contract 0089: scaffold a connector, check its fixtures with the kernel's own code, archive it)
  rangka new module <name> | new model <name> [--module <m>] | new flow <name> --on <model>.<event> | new report <name> --model <m>
    (starting .rk files that validate, every key commented, contract 0149; rangka new help lists the options)
  rangka keygen
    (prints a new key-encryption key for RANGKA_MASTER_KEY: the db secrets driver, contract 0017)
  rangka secrets rewrap --new-key-file <file> [--db <url>]
    (re-wraps every org data key under a new key-encryption key; the values stay as they are)
  rangka push keys
    (prints a new VAPID key pair for Web Push: RANGKA_VAPID_PUBLIC_KEY and RANGKA_VAPID_PRIVATE_KEY, contract 0098)
  rangka version

Settings can also come from the environment or a .env file in the current directory:
  DATABASE_URL, RANGKA_APPS, RANGKA_SITE, RANGKA_CONNECTORS, RANGKA_FIXTURES, RANGKA_ORG, RANGKA_ORG_NAME (serve: display name), RANGKA_ADDR,
  RANGKA_OWNER_EMAIL, RANGKA_OWNER_PASSWORD (seed), RANGKA_USER_PASSWORD (user add: new accounts or --reset-password),
  RANGKA_MASTER_KEY or RANGKA_MASTER_KEY_FILE (serve: the key-encryption key of the db secrets driver),
  RANGKA_PACKAGES (the package cache), RANGKA_PACKAGE_INDEX (the package index URL), RANGKA_BACKUP_DIR (purge backups),
  RANGKA_FILES_DRIVER (local or s3) and RANGKA_S3_* (the bucket, endpoint and key pair, contract 0097),
  RANGKA_VAPID_PUBLIC_KEY, RANGKA_VAPID_PRIVATE_KEY, RANGKA_VAPID_SUBJECT, RANGKA_FCM_CREDENTIALS (serve: push notifications),
  RANGKA_DB_ISOLATION, RANGKA_DB_ISOLATION_HOST (a new installation's tenant isolation mode, contract 0160). Values already set in the environment win.

Start a new project: npm create @rangka-os@latest my-shop
`)
}

func main() {
	loadDotEnv(".env")
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	// rangka connector new|test|pack (contract 0089); import-openapi (contract 0078) goes on to the switch
	if code, ok := connectorSDK(os.Args[1:]); ok {
		os.Exit(code)
	}
	var code int
	switch os.Args[1] {
	case "validate":
		code = cmdValidate(os.Args[2:])
	case "migrate":
		code = cmdMigrate(os.Args[2:])
	case "seed":
		code = cmdSeed(os.Args[2:])
	case "test":
		code = cmdTest(os.Args[2:])
	case "user":
		code = cmdUser(os.Args[2:])
	case "ip-allowlist":
		code = cmdIPAllowlist(os.Args[2:])
	case "plan":
		code = cmdPlan(os.Args[2:])
	case "numbering":
		code = cmdNumbering(os.Args[2:])
	case "serve":
		code = cmdServe(os.Args[2:])
	case "backup":
		code = cmdBackup(os.Args[2:])
	case "restore":
		code = cmdRestore(os.Args[2:])
	case "files":
		code = cmdFiles(os.Args[2:])
	case "scheduler":
		code = cmdScheduler(os.Args[2:])
	case "sandbox":
		code = cmdSandbox(os.Args[2:])
	case "isolation":
		code = cmdIsolation(os.Args[2:])
	case "translations":
		code = cmdTranslations(os.Args[2:])
	case "catalogue":
		code = cmdCatalogue(os.Args[2:])
	case "install":
		code = cmdInstall(os.Args[2:])
	case "upgrade":
		code = cmdUpgrade(os.Args[2:])
	case "uninstall":
		code = cmdUninstall(os.Args[2:])
	case "rollback":
		code = cmdRollback(os.Args[2:])
	case "purge":
		code = cmdPurge(os.Args[2:])
	case "packages":
		code = cmdPackages(os.Args[2:])
	case "package":
		code = cmdPackage(os.Args[2:])
	case "connector":
		code = cmdConnector(os.Args[2:])
	case "new":
		code = cmdNew(os.Args[2:])
	case "skills":
		code = cmdSkills(os.Args[2:])
	case "keygen":
		code = cmdKeygen(os.Args[2:])
	case "secrets":
		code = cmdSecrets(os.Args[2:])
	case "push":
		code = cmdPush(os.Args[2:])
	case "version", "--version":
		fmt.Println("rangka", Version)
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		usage()
		code = 2
	}
	os.Exit(code)
}
