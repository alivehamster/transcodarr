package internal

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gofiber/contrib/v3/websocket/event"
)

var videoExtensions = map[string]struct{}{
	".mkv":  {},
	".mp4":  {},
	".m4v":  {},
	".avi":  {},
	".mov":  {},
	".wmv":  {},
	".mpg":  {},
	".mpeg": {},
	".ts":   {},
	".m2ts": {},
	".mts":  {},
	".vob":  {},
	".flv":  {},
	".webm": {},
}

func GetlibItems(lib Library) []string {
	var paths []string

	for _, dir := range lib.Config.Dirs {
		filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			ext := strings.ToLower(filepath.Ext(path))
			if _, ok := videoExtensions[ext]; ok && !strings.Contains(filepath.Base(path), ".tmp.") {
				paths = append(paths, path)
			}
			return nil
		})
	}

	return paths
}

func probeMediaInfo(path string) (*mediaInfoOutput, error) {
	out, err := exec.Command("mediainfo", "--Output=JSON", path).Output()
	if err != nil {
		return nil, err
	}
	var res mediaInfoOutput
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func getCodec(path string) (string, error) {
	info, err := probeMediaInfo(path)
	if err != nil {
		return "", err
	}
	for _, t := range info.Media.Track {
		if t.Type == "Video" {
			return strings.ToLower(strings.TrimSpace(t.Format)), nil
		}
	}
	return "", nil
}

func getBitrate(path string) (int, error) {
	info, err := probeMediaInfo(path)
	if err != nil {
		return 0, err
	}

	var generalBitrate, videoBitrate string
	for _, t := range info.Media.Track {
		switch t.Type {
		case "General":
			generalBitrate = strings.TrimSpace(t.OverallBitRate)
		case "Video":
			if videoBitrate == "" {
				videoBitrate = strings.TrimSpace(t.BitRate)
			}
		}
	}

	bitrateValue := generalBitrate
	if bitrateValue == "" {
		bitrateValue = videoBitrate
	}
	if bitrateValue == "" {
		return 0, nil
	}

	bitrateFloat, err := strconv.ParseFloat(bitrateValue, 64)
	if err != nil {
		return 0, err
	}

	return int(bitrateFloat) / 1000, nil
}

func logMsg(msg string) string {
	log.Println(msg)
	return fmt.Sprintf("%s %s", time.Now().Format(time.DateTime), msg)
}

func SaveHistory(db *sql.DB, text string) {
	if _, err := db.Exec("INSERT INTO history (text) VALUES (?)", text); err != nil {
		log.Printf("Failed to save history: %s", err.Error())
	}
}

func addSkip(db *sql.DB, libID int, path, description string) error {
	_, err := db.Exec("INSERT INTO skiplist (library_id, path, description) VALUES (?, ?, ?)", libID, path, description)
	return err
}

func getSkipMap(db *sql.DB, libraryID int) (map[string]struct{}, error) {
	rows, err := db.Query("SELECT path FROM skiplist WHERE library_id = ?", libraryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	skipMap := make(map[string]struct{})
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			log.Printf("Failed to scan skiplist: %s", err.Error())
			continue
		}
		skipMap[path] = struct{}{}
	}
	return skipMap, nil
}

func replaceFile(src string, dst string) error {
	err := os.Rename(src, dst)
	if err == nil {
		return nil
	}
	defer os.Remove(src)

	if !errors.Is(err, syscall.EXDEV) {
		return err
	}

	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer srcFile.Close()

	srcInfo, err := srcFile.Stat()
	if err != nil {
		return err
	}

	tempFile, err := os.CreateTemp(filepath.Dir(dst), ".transcodarr-replace-*")
	if err != nil {
		return err
	}
	tempPath := tempFile.Name()

	defer func() {
		tempFile.Close()
		os.Remove(tempPath)
	}()

	if _, err := io.Copy(tempFile, srcFile); err != nil {
		return err
	}

	if err := tempFile.Sync(); err != nil {
		return err
	}

	if err := tempFile.Close(); err != nil {
		return err
	}

	if err := os.Chmod(tempPath, srcInfo.Mode()); err != nil {
		return err
	}

	if err := os.Rename(tempPath, dst); err != nil {
		return err
	}

	return nil
}

func BroadcastJobState(jobID int) {
	message, err := json.Marshal(struct {
		Job int `json:"job"`
	}{Job: jobID})
	if err != nil {
		log.Printf("Failed to encode job state: %v", err)
		return
	}
	event.Broadcast(message, event.TextMessage)
}
