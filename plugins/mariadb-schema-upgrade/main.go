// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: MIT

// mariadb-schema-upgrade is an nfx plugin helper that upgrades the MariaDB
// system tables when the data directory was created by a different
// major/minor release. It mirrors the pre-nfx bash behaviour:
//
//   - no data directory / no .version  -> nothing to do
//   - same major.minor                 -> nothing to do
//   - DB_AUTO_UPGRADE not true or no ROOT_PASS -> warn and record in .version
//   - otherwise start a temporary grant-table-less server, run
//     mariadb-upgrade, stop it and record the result in .version
package main

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const (
	dialect = "2006-01-02 15:04:05 MST"
	waitFor = 120 * time.Second
)

func getenv(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok && value != "" {
		return value
	}
	return fallback
}

// major returns the "MAJOR.MINOR" part of a MariaDB version string.
func major(version string) string {
	version = strings.TrimSpace(version)
	if i := strings.IndexByte(version, '-'); i >= 0 {
		version = version[:i]
	}
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 2 {
		return version
	}
	return parts[0] + "." + parts[1]
}

// stamp prepends a line to the version file, keeping the previous history.
func stamp(versionFile, line string) error {
	old, err := os.ReadFile(versionFile)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	tmp := versionFile + ".new"
	if err := os.WriteFile(tmp, []byte(line+"\n"+string(old)), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, versionFile)
}

// detectVersion returns the running server version. Build ARGs are not part
// of the runtime environment, so ask the binary (as the old bash did).
func detectVersion() string {
	if v := getenv("MARIADB_VERSION", ""); v != "" {
		return v
	}
	out, err := exec.Command("mariadbd", "--version").Output()
	if err != nil {
		return ""
	}
	return regexp.MustCompile(`\d+\.\d+\.\d+`).FindString(string(out))
}

func main() {
	data := strings.TrimSuffix(getenv("DATA_PATH", ""), "/")
	versionFile := data + "/.version"
	socket := strings.TrimSuffix(getenv("SOCKET_PATH", ""), "/") + "/" + getenv("SOCKET_FILE", "")
	runVersion := detectVersion()

	// First install: record the version the data directory was created with.
	if _, err := os.Stat(versionFile); os.IsNotExist(err) {
		if runVersion == "" {
			return
		}
		line := fmt.Sprintf("%s first installed on %s", runVersion, time.Now().Format(dialect))
		if err := stamp(versionFile, line); err != nil {
			fmt.Fprintf(os.Stderr, "cannot create %s: %v\n", versionFile, err)
		}
		return
	}

	if fi, err := os.Stat(data + "/mysql"); err != nil || !fi.IsDir() {
		return // nothing installed yet
	}
	if runVersion == "" {
		return
	}
	raw, err := os.ReadFile(versionFile)
	if err != nil {
		return
	}

	fields := strings.Fields(strings.SplitN(string(raw), "\n", 2)[0])
	fileVersion := ""
	if len(fields) > 0 {
		fileVersion = fields[0]
	}

	runMajor, fileMajor := major(runVersion), major(fileVersion)
	if runMajor == fileMajor {
		return
	}

	fmt.Printf("MariaDB data files are version %q, image runtime is %q\n", fileMajor, runMajor)

	stampWithoutUpgrade := func() {
		line := fmt.Sprintf("%s started being used without executing mariadb-upgrade on %s",
			runVersion, time.Now().Format(dialect))
		if err := stamp(versionFile, line); err != nil {
			fmt.Fprintf(os.Stderr, "cannot update %s: %v\n", versionFile, err)
		}
	}

	switch strings.ToLower(getenv("DB_AUTO_UPGRADE", "")) {
	case "true", "yes", "1":
	default:
		fmt.Println("DB_AUTO_UPGRADE is disabled - skipping schema upgrade")
		stampWithoutUpgrade()
		return
	}

	if getenv("ROOT_PASS", "") == "" {
		fmt.Println("ROOT_PASS is not set - cannot upgrade automatically")
		stampWithoutUpgrade()
		return
	}

	fmt.Printf("Upgrading MariaDB data files to %q\n", runVersion)
	if err := upgrade(socket); err != nil {
		fmt.Fprintf(os.Stderr, "MariaDB schema upgrade failed: %v\n", err)
		os.Exit(1)
	}

	line := fmt.Sprintf("%s upgraded on %s", runVersion, time.Now().Format(dialect))
	if err := stamp(versionFile, line); err != nil {
		fmt.Fprintf(os.Stderr, "cannot update %s: %v\n", versionFile, err)
		os.Exit(1)
	}
	fmt.Printf("MariaDB schema upgraded to %q\n", runVersion)
}

// upgrade runs mariadb-upgrade against a temporary server.
func upgrade(socket string) error {
	_ = os.Remove(socket)

	server := exec.Command("mariadbd",
		"--defaults-file=/etc/my.cnf",
		"--skip-name-resolve",
		"--skip-networking=on",
		"--skip-grant-tables",
		"--console",
		"--user=mariadb",
	)
	server.Stdout = os.Stdout
	server.Stderr = os.Stderr
	if err := server.Start(); err != nil {
		return fmt.Errorf("start mariadbd: %w", err)
	}
	exited := false
	defer func() {
		if !exited {
			_ = server.Process.Kill()
			_, _ = server.Process.Wait()
		}
	}()

	deadline := time.Now().Add(waitFor)
	for {
		if fi, err := os.Stat(socket); err == nil && fi.Mode()&os.ModeSocket != 0 {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for socket %q", socket)
		}
		time.Sleep(time.Second)
	}

	upgrade := exec.Command("mariadb-upgrade", "-uroot", "--silent")
	upgrade.Stdout = os.Stdout
	upgrade.Stderr = os.Stderr
	upgradeErr := upgrade.Run()

	shutdown := exec.Command("mariadb-admin", "--socket="+socket, "-uroot", "shutdown")
	shutdown.Stdout = os.Stdout
	shutdown.Stderr = os.Stderr
	if err := shutdown.Run(); err != nil {
		_ = server.Process.Kill()
	}
	_, _ = server.Process.Wait()
	exited = true

	if upgradeErr != nil {
		return fmt.Errorf("mariadb-upgrade: %w", upgradeErr)
	}
	return nil
}
