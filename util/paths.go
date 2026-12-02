package util

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
)

const (
	AppConfigDir = ".config/stegodon"
)

// GetConfigDir returns the stegodon config directory path (~/.config/stegodon/)
// and creates it if it doesn't exist
func GetConfigDir() (string, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get user home directory: %w", err)
	}

	configDir := filepath.Join(homeDir, AppConfigDir)

	// Create directory if it doesn't exist. It holds the database (with users'
	// private keys) and the SSH host key, so only the owner may access it.
	if err := EnsurePrivateDir(configDir); err != nil {
		return "", fmt.Errorf("failed to create config directory: %w", err)
	}

	return configDir, nil
}

// EnsurePrivateDir creates dir with mode 0700, or tightens an existing directory
// that is accessible by group or others (older versions created them with 0755).
func EnsurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0077 != 0 {
		if err := os.Chmod(dir, 0700); err != nil {
			slog.Warn("Could not restrict directory permissions", "path", dir, "error", err)
		} else {
			slog.Info("Restricted directory permissions to 0700", "path", dir)
		}
	}
	return nil
}

// RestrictFilePermissions sets existing files to mode 0600 if group or others
// can access them. Missing files are ignored.
func RestrictFilePermissions(paths ...string) {
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil || info.Mode().Perm()&0077 == 0 {
			continue
		}
		if err := os.Chmod(p, 0600); err != nil {
			slog.Warn("Could not restrict file permissions", "path", p, "error", err)
		}
	}
}

// ResolveFilePath resolves a file path with the following priority:
// 1. Local working directory (e.g., ./database.db)
// 2. User config directory (e.g., ~/.config/stegodon/database.db)
// 3. Returns the user config directory path if neither exists (for creation)
func ResolveFilePath(filename string) string {
	// Check local directory first
	if _, err := os.Stat(filename); err == nil {
		return filename
	}

	// Try user config directory
	configDir, err := GetConfigDir()
	if err != nil {
		// Fallback to local directory if we can't get config dir
		return filename
	}

	userPath := filepath.Join(configDir, filename)

	// If file exists in user dir, return that path
	if _, err := os.Stat(userPath); err == nil {
		return userPath
	}

	// Neither exists, return user config path (for creation)
	return userPath
}

// ResolveFilePathWithSubdir resolves a file path in a subdirectory
// Priority:
// 1. Local working directory (e.g., ./.ssh/stegodonhostkey)
// 2. User config directory (e.g., ~/.config/stegodon/.ssh/stegodonhostkey)
// 3. Returns the user config directory path if neither exists (for creation)
func ResolveFilePathWithSubdir(subdir, filename string) string {
	localPath := filepath.Join(subdir, filename)

	// Check local directory first
	if _, err := os.Stat(localPath); err == nil {
		return localPath
	}

	// Try user config directory
	configDir, err := GetConfigDir()
	if err != nil {
		// Fallback to local directory if we can't get config dir
		return localPath
	}

	userSubdir := filepath.Join(configDir, subdir)
	userPath := filepath.Join(userSubdir, filename)

	// If file exists in user dir, return that path
	if _, err := os.Stat(userPath); err == nil {
		return userPath
	}

	// Neither exists, create subdirectory and return user config path
	if err := EnsurePrivateDir(userSubdir); err != nil {
		slog.Warn("Could not create directory", "path", userSubdir, "error", err)
	}
	return userPath
}
