package main

import (
	"database/sql"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strconv"

	"github.com/alivehamster/transcodarr/internal"
	"github.com/gofiber/contrib/v3/websocket/event"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/static"
	_ "github.com/mattn/go-sqlite3"
	"github.com/robfig/cron/v3"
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

func main() {

	port := "8080"

	dir, err := filepath.Abs("./config")
	if err != nil {
		log.Fatal("Failed to resolve current directory:", err)
	}

	if err := os.MkdirAll(dir, 0755); err != nil {
		log.Fatal("Failed to create config directory:", err)
	}

	db, err := sql.Open("sqlite3", filepath.Join(dir, "database.db"))
	if err != nil {
		log.Fatal("Failed to open database:", err)
	}
	defer db.Close()

	err = db.Ping()
	if err != nil {
		log.Fatal("Failed to connect to database:", err)
	}

	log.Println("Database connected successfully")

	_, err = db.Exec("PRAGMA foreign_keys = ON")
	if err != nil {
		log.Fatal("Failed to enable foreign keys:", err)
	}

	createTableSQL := `
		CREATE TABLE IF NOT EXISTS libraries (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT,
			cron TEXT,
			lastRun TEXT,
			config TEXT
		);
		CREATE TABLE IF NOT EXISTS history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			text TEXT
		);
		CREATE TABLE IF NOT EXISTS skiplist (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			library_id INTEGER NOT NULL,
			path TEXT,
			description TEXT,
			FOREIGN KEY (library_id) REFERENCES libraries(id) ON DELETE CASCADE
		);`

	_, err = db.Exec(createTableSQL)
	if err != nil {
		log.Fatal("Failed to create tables:", err)
	}

	js := internal.NewJobScheduler()
	js.SetJobStateCallback(internal.BroadcastJobState)

	err = js.StartJobs(db)
	if err != nil {
		log.Fatal("Failed to start jobs:", err)
	}

	app := fiber.New()

	api := app.Group("/api")
	libraries := api.Group("/libraries")
	jobs := api.Group("/jobs")
	profiles := api.Group("/profiles")
	skiplist := api.Group("/skiplist")
	history := api.Group("/history")

	// Libraries
	libraries.Get("/list", func(c fiber.Ctx) error {
		var libraries []internal.Library

		rows, err := db.Query("SELECT id, name, cron, COALESCE(lastRun, '') FROM libraries")
		if err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to fetch libraries"})
		}
		defer rows.Close()

		for rows.Next() {
			var lib internal.Library
			if err := rows.Scan(&lib.ID, &lib.Name, &lib.Cron, &lib.LastRun); err != nil {
				return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to parse library data"})
			}
			lib.NextRun = js.NextRun(lib.ID)
			libraries = append(libraries, lib)
		}
		if err := rows.Err(); err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Error iterating library data"})
		}

		return c.JSON(libraries)
	})

	libraries.Get("/get/:id", func(c fiber.Ctx) error {
		id, err := strconv.Atoi(c.Params("id"))
		if err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "Invalid library ID"})
		}

		row := db.QueryRow("SELECT id, name, cron, config FROM libraries WHERE id = ?", id)
		var lib internal.Library
		var configJSON string
		if err := row.Scan(&lib.ID, &lib.Name, &lib.Cron, &configJSON); err != nil {
			if err == sql.ErrNoRows {
				return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "Library not found"})
			}
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to fetch library"})
		}

		if err := json.Unmarshal([]byte(configJSON), &lib.Config); err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to parse library config"})
		}

		return c.JSON(lib)
	})

	libraries.Get("/files/:id", func(c fiber.Ctx) error {
		id, err := strconv.Atoi(c.Params("id"))
		if err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "Invalid library ID"})
		}

		var lib internal.Library
		var configJSON string
		row := db.QueryRow("SELECT id, name, cron, config FROM libraries WHERE id = ?", id)
		if err := row.Scan(&lib.ID, &lib.Name, &lib.Cron, &configJSON); err != nil {
			if err == sql.ErrNoRows {
				return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "Library not found"})
			}
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to fetch library"})
		}

		if err := json.Unmarshal([]byte(configJSON), &lib.Config); err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to parse library config"})
		}

		return c.JSON(internal.GetlibItems(lib))
	})

	libraries.Post("/create", func(c fiber.Ctx) error {
		var lib internal.Library
		if err := c.Bind().JSON(&lib); err != nil {
			return c.Status(fiber.StatusBadRequest).SendString(err.Error())
		}

		if _, err := cron.ParseStandard(lib.Cron); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "Invalid cron expression"})
		}

		configJSON, err := json.Marshal(lib.Config)
		if err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to serialize library config"})
		}

		result, err := db.Exec("INSERT INTO libraries (name, cron, config) VALUES (?, ?, ?)", lib.Name, lib.Cron, string(configJSON))
		if err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to create library"})
		}

		id, _ := result.LastInsertId()
		lib.ID = int(id)
		if err := js.EditSchedule(db, lib); err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to schedule job"})
		}

		return c.JSON(lib)
	})

	libraries.Put("/edit", func(c fiber.Ctx) error {
		var lib internal.Library
		if err := c.Bind().JSON(&lib); err != nil {
			return c.Status(fiber.StatusBadRequest).SendString(err.Error())
		}

		if _, err := cron.ParseStandard(lib.Cron); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "Invalid cron expression"})
		}

		configJSON, err := json.Marshal(lib.Config)
		if err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to serialize library config"})
		}

		result, err := db.Exec("UPDATE libraries SET name = ?, cron = ?, config = ? WHERE id = ?", lib.Name, lib.Cron, string(configJSON), lib.ID)
		if err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to update library"})
		}

		rows, _ := result.RowsAffected()
		if rows == 0 {
			return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "Library not found"})
		}
		if err := js.EditSchedule(db, lib); err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to schedule job"})
		}

		return c.JSON(lib)
	})

	libraries.Delete("/delete/:id", func(c fiber.Ctx) error {
		id, err := strconv.Atoi(c.Params("id"))
		if err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "Invalid library ID"})
		}

		if _, err := db.Exec("DELETE FROM libraries WHERE id = ?", id); err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to delete library"})
		}
		js.DeleteJob(id)
		return c.SendStatus(fiber.StatusOK)
	})

	// Jobs
	jobs.Get("/running", event.New(func(c *event.Websocket) {
		jobID := js.RunningJob()

		message, err := json.Marshal(struct {
			Job int `json:"job"`
		}{Job: jobID})
		if err != nil {
			log.Printf("Failed to encode job state: %v", err)
			return
		}
		c.Emit(message, event.TextMessage)
	}))

	jobs.Post("/run/:id", func(c fiber.Ctx) error {
		id, err := strconv.Atoi(c.Params("id"))
		if err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "Invalid library ID"})
		}
		go js.RunJob(db, id)
		return c.JSON(fiber.Map{"message": "Job triggered"})
	})

	// profiles
	profiles.Get("/", func(c fiber.Ctx) error {
		profiles, err := internal.GetHandBrakeProfiles()
		if err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to fetch HandBrake profiles"})
		}
		return c.JSON(profiles)
	})

	profiles.Get("/custom/get", func(c fiber.Ctx) error {
		data, err := os.ReadFile("config/custom-presets.json")
		if err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to read custom profile"})
		}
		c.Set("Content-Type", "application/json")
		return c.Send(data)
	})

	profiles.Put("/custom/set", func(c fiber.Ctx) error {
		data := c.Body()
		if !json.Valid(data) {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "Invalid JSON"})
		}
		if err := os.WriteFile("config/custom-presets.json", data, 0644); err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to save custom profile"})
		}
		return c.SendStatus(fiber.StatusOK)
	})

	// Skiplist
	skiplist.Get("/get/:id", func(c fiber.Ctx) error {
		id, err := strconv.Atoi(c.Params("id"))
		if err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "Invalid library ID"})
		}
		rows, err := db.Query("SELECT id, path, description FROM skiplist WHERE library_id = ?", id)
		if err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to fetch skiplist"})
		}
		defer rows.Close()

		var skiplist []internal.Skip
		for rows.Next() {
			var skip internal.Skip
			if err := rows.Scan(&skip.ID, &skip.Path, &skip.Description); err != nil {
				return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to parse skiplist data"})
			}
			skiplist = append(skiplist, skip)
		}
		if skiplist == nil {
			skiplist = []internal.Skip{}
		}
		return c.JSON(skiplist)
	})

	skiplist.Post("/update/:id", func(c fiber.Ctx) error {
		var payload struct {
			Add    []string `json:"add"`
			Remove []int    `json:"remove"`
		}
		id, err := strconv.Atoi(c.Params("id"))
		if err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "Invalid library ID"})
		}
		if err := c.Bind().JSON(&payload); err != nil {
			return c.Status(fiber.StatusBadRequest).SendString(err.Error())
		}

		tx, err := db.Begin()
		if err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to update skip"})
		}
		for _, path := range payload.Add {
			if _, err := tx.Exec("INSERT INTO skiplist (library_id, path, description) VALUES (?, ?, ?)", id, path, "Manually added"); err != nil {
				tx.Rollback()
				return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to add skip"})
			}
		}
		for _, idToRemove := range payload.Remove {
			if _, err := tx.Exec("DELETE FROM skiplist WHERE id = ?", idToRemove); err != nil {
				tx.Rollback()
				return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to delete skip"})
			}
		}
		if err := tx.Commit(); err != nil {
			tx.Rollback()
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to update skip"})
		}
		return c.SendStatus(fiber.StatusOK)
	})

	// History
	history.Get("/get", func(c fiber.Ctx) error {
		rows, err := db.Query("SELECT text FROM history ORDER BY id DESC LIMIT 1000")
		if err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to fetch history"})
		}
		defer rows.Close()

		history := []string{}
		for rows.Next() {
			var text string
			if err := rows.Scan(&text); err != nil {
				return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to parse history data"})
			}
			history = append(history, text)
		}
		if err := rows.Err(); err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Error iterating history data"})
		}
		return c.JSON(history)
	})

	history.Delete("/clear", func(c fiber.Ctx) error {
		if _, err := db.Exec("DELETE FROM history"); err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to clear history"})
		}
		return c.SendStatus(fiber.StatusOK)
	})

	app.Use(static.New("./frontend/dist"))
	app.Get("*", func(c fiber.Ctx) error {
		return c.SendFile("./frontend/dist/index.html")
	})

	log.Println("Server starting on", port)
	log.Fatal(app.Listen(":" + port))

}
