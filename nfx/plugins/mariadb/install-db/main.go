// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

var versionRe = regexp.MustCompile(`[0-9]+\.[0-9]+\.[0-9]+`)

func getenv(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok && value != "" {
		return value
	}
	return fallback
}

func mariadbdVersion() string {
	out, err := exec.Command("mariadbd", "--version").Output()
	if err != nil {
		return ""
	}
	return versionRe.FindString(string(out))
}

func main() {
	data := strings.TrimSuffix(getenv("DATA_PATH", "/data/"), "/")
	share := getenv("MARIADB_SHARE_DIR", "/usr/share/mariadb")
	if fi, err := os.Stat(filepath.Join(data, "mysql")); err == nil && fi.IsDir() {
		return
	}
	if err := os.MkdirAll(data, 0o770); err != nil {
		fmt.Fprintf(os.Stderr, "mariadb-install-db: cannot create %s: %v\n", data, err)
		os.Exit(1)
	}
	files := []string{
		"mariadb_system_tables.sql",
		"mariadb_performance_tables.sql",
		"mariadb_system_tables_data.sql",
		"fill_help_tables.sql",
		"maria_add_gis_sp_bootstrap.sql",
		"mariadb_sys_schema.sql",
		"mariadb_test_db.sql",
	}
	var sql bytes.Buffer
	sql.WriteString("create database if not exists mysql;\nuse mysql;\nSET @auth_root_socket=NULL;\n")
	for _, name := range files {
		path := filepath.Join(share, name)
		body, err := os.ReadFile(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mariadb-install-db: cannot read %s: %v\n", path, err)
			os.Exit(1)
		}
		sql.Write(body)
		sql.WriteByte('\n')
	}
	args := []string{
		"--defaults-file=/etc/my.cnf",
		"--bootstrap",
		"--silent-startup",
		"--basedir=/usr",
		"--datadir=" + data,
		"--log-warnings=0",
		"--enforce-storage-engine=",
		"--plugin-dir=/usr/lib/mariadb/plugin",
		"--max_allowed_packet=8M",
		"--net_buffer_length=16K",
	}
	if os.Geteuid() == 0 {
		args = append(args, "--user=mariadb")
	}
	cmd := exec.Command("mariadbd", args...)
	cmd.Stdin = &sql
	cmd.Stdout = io.Discard
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "mariadb-install-db: system table bootstrap failed: %v\n", err)
		os.Exit(1)
	}
	if version := mariadbdVersion(); version != "" {
		if err := os.WriteFile(filepath.Join(data, "mariadb_upgrade_info"), []byte(version+"-MariaDB"), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "mariadb-install-db: cannot write mariadb_upgrade_info: %v\n", err)
			os.Exit(1)
		}
	}
}
