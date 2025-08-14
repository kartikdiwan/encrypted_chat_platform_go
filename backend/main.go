package main

import (
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/gorilla/mux"
	"github.com/rs/cors"
	socketio "github.com/googollee/go-socket.io"
	_ "modernc.org/sqlite"
)

// Keep names consistent with your Python code
const DB_NAME = "chat.db"

// Adjust these if your frontend lives elsewhere
var (
	templateFolder = "../frontend/templates"
	staticFolder   = "../frontend/static"
)

// rooms: map room -> list of usernames (encrypted)
var (
	rooms   = make(map[string][]string)
	roomsMu sync.Mutex
)

// user_sessions: sid -> {"username": ..., "room": ...}
var (
	user_sessions   = make(map[string]map[string]string)
	sessionsMu sync.Mutex
)

var db *sql.DB

func main() {
	// Open (and create if not exists) SQLite DB
	var err error
	db, err = sql.Open("sqlite", DB_NAME)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer db.Close()

	if err := initDB(); err != nil {
		log.Fatalf("init db: %v", err)
	}

	// Socket.IO server (default namespace "/")
	srv := socketio.NewServer(nil)
	globalSIO = srv

	srv.OnConnect("/", func(s socketio.Conn) error {
		log.Printf("[socket] connect: %s", s.ID())
		return nil
	})

	srv.OnEvent("/", "join", func(s socketio.Conn, data map[string]string) {
		username := data["username"] // encrypted
		room := data["room"]
		s.Join(room)

		// track session
		sessionsMu.Lock()
		user_sessions[s.ID()] = map[string]string{"username": username, "room": room}
		sessionsMu.Unlock()

		// update rooms
		roomsMu.Lock()
		list := rooms[room]
		if !contains(list, username) {
			rooms[room] = append(list, username)
		}
		users := append([]string(nil), rooms[room]...) // copy for broadcast
		roomsMu.Unlock()

		// broadcast user list to room
		srv.BroadcastToRoom("/", room, "user_list", map[string]interface{}{"users": users})
	})

	srv.OnEvent("/", "leave", func(s socketio.Conn, data map[string]string) {
		username := data["username"] // encrypted
		room := data["room"]
		s.Leave(room)

		// remove from room list
		roomsMu.Lock()
		if list, ok := rooms[room]; ok {
			rooms[room] = remove(list, username)
		}
		users := append([]string(nil), rooms[room]...)
		roomsMu.Unlock()

		// cleanup this sid if present
		sessionsMu.Lock()
		delete(user_sessions, s.ID())
		sessionsMu.Unlock()

		srv.BroadcastToRoom("/", room, "user_list", map[string]interface{}{"users": users})
	})

	srv.OnEvent("/", "message", func(s socketio.Conn, data map[string]string) {
		msg := data["msg"]
		username := data["username"]
		room := data["room"]
		timestamp := data["timestamp"]

		if err := insertMessage(room, username, msg, timestamp); err != nil {
			log.Printf("insert message error: %v", err)
			return
		}

		payload := map[string]string{
			"msg":       msg,
			"username":  username,
			"timestamp": timestamp,
		}
		srv.BroadcastToRoom("/", room, "message", payload)
	})

	srv.OnDisconnect("/", func(s socketio.Conn, reason string) {
		log.Printf("[socket] disconnect: %s (%s)", s.ID(), reason)

		// get session info and update room user list
		sessionsMu.Lock()
		info, ok := user_sessions[s.ID()]
		if ok {
			delete(user_sessions, s.ID())
		}
		sessionsMu.Unlock()

		if ok {
			username := info["username"]
			room := info["room"]

			roomsMu.Lock()
			if list, ok := rooms[room]; ok {
				rooms[room] = remove(list, username)
			}
			users := append([]string(nil), rooms[room]...)
			roomsMu.Unlock()

			srv.BroadcastToRoom("/", room, "user_list", map[string]interface{}{"users": users})
		}
	})

	srv.OnError("/", func(s socketio.Conn, e error) {
		log.Printf("[socket] error: %v", e)
	})

	go func() {
		// socket.io uses polling & websocket under /socket.io/
		if err := srv.Serve(); err != nil {
			log.Fatalf("socketio listen error: %v", err)
		}
	}()
	defer srv.Close()

	// HTTP router
	r := mux.NewRouter()

	// REST endpoints
	r.HandleFunc("/register", register).Methods(http.MethodPost)
	r.HandleFunc("/login", login).Methods(http.MethodPost)
	r.HandleFunc("/history/{room}", history).Methods(http.MethodGet)
	r.HandleFunc("/clear_history", clearHistory).Methods(http.MethodPost)

	// Serve index.html at root (mimics Flask render_template)
	r.HandleFunc("/", serveIndex).Methods(http.MethodGet)

	// Static files (mimics Flask static_folder)
	r.PathPrefix("/static/").Handler(http.StripPrefix("/static/", http.FileServer(http.Dir(staticFolder))))

	// Socket.IO endpoint must be reachable by the default client path
	r.PathPrefix("/socket.io/").Handler(srv)

	// CORS like Flask-CORS(cors_allowed_origins="*")
	c := cors.New(cors.Options{
		AllowedOrigins:   []string{"*"},
		AllowedMethods:   []string{http.MethodGet, http.MethodPost, http.MethodOptions},
		AllowedHeaders:   []string{"*"},
		AllowCredentials: true,
	})

	addr := ":5000" // match Flask default
	log.Printf("listening on http://localhost%s", addr)
	if err := http.ListenAndServe(addr, c.Handler(r)); err != nil {
		log.Fatalf("server error: %v", err)
	}
}

// ---------- DB & HTTP handlers ----------

func initDB() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			username TEXT UNIQUE NOT NULL,
			password_hash TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			room TEXT NOT NULL,
			username TEXT NOT NULL,
			content TEXT NOT NULL,
			timestamp TEXT NOT NULL
		)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}
	return nil
}

func register(w http.ResponseWriter, r *http.Request) {
	type req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	var body req
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{"success": false, "message": "Bad JSON"})
		return
	}

	// Check existing user
	var exists int
	err := db.QueryRow("SELECT 1 FROM users WHERE username = ? LIMIT 1", body.Username).Scan(&exists)
	if err == nil {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": false, "message": "Username already exists"})
		return
	}
	if err != sql.ErrNoRows && err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{"success": false, "message": "DB error"})
		return
	}

	// NOTE: stores password as-is to match your current behavior
	// Consider hashing with bcrypt for production.
	if _, err := db.Exec("INSERT INTO users (username, password_hash) VALUES (?, ?)", body.Username, body.Password); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{"success": false, "message": "Insert failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true})
}

func login(w http.ResponseWriter, r *http.Request) {
	type req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	var body req
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{"success": false, "message": "Bad JSON"})
		return
	}

	var hash string
	err := db.QueryRow("SELECT password_hash FROM users WHERE username = ?", body.Username).Scan(&hash)
	if err == sql.ErrNoRows || (err == nil && hash != body.Password) {
		writeJSON(w, http.StatusOK, map[string]interface{}{"success": false, "message": "Invalid credentials."})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{"success": false, "message": "DB error"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "message": "Login successful!"})
}

func history(w http.ResponseWriter, r *http.Request) {
	room := mux.Vars(r)["room"]
	rows, err := db.Query("SELECT username, content, timestamp FROM messages WHERE room = ? ORDER BY id ASC", room)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{"success": false, "message": "DB error"})
		return
	}
	defer rows.Close()

	type message struct {
		Username  string `json:"username"`
		Content   string `json:"content"`
		Timestamp string `json:"timestamp"`
	}
	var messages []message
	for rows.Next() {
		var m message
		if err := rows.Scan(&m.Username, &m.Content, &m.Timestamp); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]interface{}{"success": false, "message": "Scan error"})
			return
		}
		messages = append(messages, m)
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "messages": messages})
}

func clearHistory(w http.ResponseWriter, r *http.Request) {
	type req struct {
		Room string `json:"room"`
	}
	var body req
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.TrimSpace(body.Room) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]interface{}{"success": false, "message": "Bad JSON"})
		return
	}

	if _, err := db.Exec("DELETE FROM messages WHERE room = ?", body.Room); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{"success": false, "message": "DB error"})
		return
	}

	// Emit force_logout to everyone in this room (matches your Flask endpoint)
	// Note: we need access to the socket server; easiest is to capture via closure or
	// call a package-level broadcaster. For simplicity, we re-register a lightweight
	// broadcaster via HTTP handler closure. Here we instead rely on a global sender
	// by attaching to request context in main; but to keep one-file simplicity,
	// we cheat by storing the broadcaster in a global var once created.
	broadcastForceLogout(body.Room)

	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true, "message": "Chat history cleared."})
}

func serveIndex(w http.ResponseWriter, r *http.Request) {
	p := filepath.Join(templateFolder, "index.html")
	if _, err := os.Stat(p); err != nil {
		http.Error(w, "index.html not found (check templateFolder path)", http.StatusNotFound)
		return
	}
	http.ServeFile(w, r, p)
}

// ---------- helpers ----------

func insertMessage(room, username, content, timestamp string) error {
	_, err := db.Exec("INSERT INTO messages (room, username, content, timestamp) VALUES (?, ?, ?, ?)", room, username, content, timestamp)
	return err
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func remove(list []string, s string) []string {
	out := list[:0]
	for _, v := range list {
		if v != s {
			out = append(out, v)
		}
	}
	return out
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// --- broadcast glue (to emit from HTTP handler) ---

// Minimal global broadcaster to send Socket.IO events from HTTP handlers
// Without pulling in DI, we store a reference once and use it.
var globalSIO *socketio.Server

func init() {
	// noop; set in main after creation
}

func broadcastForceLogout(room string) {
	if globalSIO != nil {
		globalSIO.BroadcastToRoom("/", room, "force_logout", map[string]string{"room": room})
	}
}