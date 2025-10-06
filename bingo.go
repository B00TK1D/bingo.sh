package main

import (
	"bufio"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/ssh"
	"github.com/charmbracelet/wish"
	"github.com/charmbracelet/wish/bubbletea"
	_ "github.com/mattn/go-sqlite3"
)

const (
	dbFile       = "bingo.db"
	bingoFile    = "bingo.txt"
	host         = "0.0.0.0"
	port         = 23234
	cardSize     = 5
	activeWindow = 1 * time.Hour
	minVotes     = 2
)

var db *sql.DB

// Data structures
type User struct {
	Username  string
	PublicKey string
	Card      []string
	LastSeen  time.Time
}

var bingoSquares []string

// Model for the TUI
type model struct {
	user     *User
	mode     string // "card", "vote", "leaderboard"
	viewport viewport.Model
	selected int
	width    int
	height   int
	ready    bool
}

func (m model) Init() tea.Cmd {
	return nil
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height

		if !m.ready {
			m.viewport = viewport.New(msg.Width, msg.Height-2)
			m.ready = true
		} else {
			m.viewport.Width = msg.Width
			m.viewport.Height = msg.Height - 2
		}
		m.viewport.SetContent(m.renderView())
		return m, nil

	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c", "q":
			return m, tea.Quit
		case "c":
			m.mode = "card"
			m.viewport.SetContent(m.renderView())
		case "v":
			m.mode = "vote"
			m.selected = 0
			m.viewport.SetContent(m.renderView())
		case "l":
			m.mode = "leaderboard"
			m.viewport.SetContent(m.renderView())
		case "up", "k":
			if m.mode == "vote" && m.selected > 0 {
				m.selected--
				m.viewport.SetContent(m.renderView())
			}
		case "down", "j":
			if m.mode == "vote" {
				availableSquares := getAllSquares()
				if m.selected < len(availableSquares)-1 {
					m.selected++
					m.viewport.SetContent(m.renderView())
				}
			}
		case "enter", " ":
			if m.mode == "vote" {
				availableSquares := getAllSquares()
				if m.selected < len(availableSquares) {
					square := availableSquares[m.selected]
					m.voteForSquare(square)
					m.viewport.SetContent(m.renderView())
				}
			}
		}
	}

	var cmd tea.Cmd
	m.viewport, cmd = m.viewport.Update(msg)
	return m, cmd
}

func (m model) View() string {
	if !m.ready {
		return "Initializing..."
	}
	return m.viewport.View() + "\n" + m.renderFooter()
}

func (m *model) voteForSquare(square string) {
	// Check if vote exists
	var exists bool
	err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM votes WHERE square = ? AND username = ?)", square, m.user.Username).Scan(&exists)
	if err != nil {
		log.Printf("Error checking vote: %v", err)
		return
	}

	if exists {
		// Remove vote
		_, err = db.Exec("DELETE FROM votes WHERE square = ? AND username = ?", square, m.user.Username)
	} else {
		// Add vote
		_, err = db.Exec("INSERT INTO votes (square, username) VALUES (?, ?)", square, m.user.Username)
	}

	if err != nil {
		log.Printf("Error toggling vote: %v", err)
		return
	}

	// Check if square should be completed
	activeUsers := getActiveUsers()
	votesNeeded := len(activeUsers)/2 + minVotes

	var voteCount int
	err = db.QueryRow("SELECT COUNT(*) FROM votes WHERE square = ?", square).Scan(&voteCount)
	if err != nil {
		log.Printf("Error counting votes: %v", err)
		return
	}

	if voteCount >= votesNeeded {
		_, err = db.Exec("INSERT OR IGNORE INTO completed_squares (square) VALUES (?)", square)
		if err != nil {
			log.Printf("Error marking square as completed: %v", err)
		}
	}
}

func (m model) renderView() string {
	switch m.mode {
	case "card":
		return m.renderCard()
	case "vote":
		return m.renderVote()
	case "leaderboard":
		return m.renderLeaderboard()
	default:
		return m.renderCard()
	}
}

func (m model) renderCard() string {
	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("170")).Padding(1, 0)
	cellStyle := lipgloss.NewStyle().Width(20).Height(3).Align(lipgloss.Center, lipgloss.Center).Border(lipgloss.RoundedBorder())
	completedStyle := cellStyle.Foreground(lipgloss.Color("34")).Bold(true)
	freeStyle := cellStyle.Foreground(lipgloss.Color("220")).Bold(true)

	var b strings.Builder
	b.WriteString(titleStyle.Render(fmt.Sprintf("🎲 %s's Bingo Card 🎲", m.user.Username)))
	b.WriteString("\n\n")

	completedSquares := getCompletedSquares()

	var rows []string
	for i := range cardSize {
		var cells []string
		for j := range cardSize {
			idx := i*cardSize + j
			var cell string

			if idx == 12 { // Center square
				cell = freeStyle.Render("FREE")
			} else {
				square := m.user.Card[idx]
				if completedSquares[square] {
					cell = completedStyle.Render("✓\n" + wrapText(square, 18))
				} else {
					cell = cellStyle.Render(wrapText(square, 18))
				}
			}
			cells = append(cells, cell)
		}
		rows = append(rows, lipgloss.JoinHorizontal(lipgloss.Top, cells...))
	}

	b.WriteString(lipgloss.JoinVertical(lipgloss.Left, rows...))

	bingos := checkBingos(m.user)
	if bingos > 0 {
		bingoStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("226")).Padding(1, 0)
		b.WriteString("\n" + bingoStyle.Render(fmt.Sprintf("🎉 BINGO! You have %d bingo(s)! 🎉", bingos)))
	}

	return b.String()
}

func (m model) renderVote() string {
	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("170")).Padding(1, 0)
	itemStyle := lipgloss.NewStyle().PaddingLeft(2)
	selectedStyle := lipgloss.NewStyle().PaddingLeft(2).Foreground(lipgloss.Color("170")).Bold(true)

	var b strings.Builder
	b.WriteString(titleStyle.Render("📊 Vote for Completed Squares 📊"))
	b.WriteString("\n\n")

	availableSquares := getAllSquares()
	activeUsers := getActiveUsers()
	votesNeeded := len(activeUsers)/2 + minVotes

	if len(availableSquares) == 0 {
		b.WriteString(itemStyle.Render("No squares available to vote on!"))
	} else {
		for i, square := range availableSquares {
			var voteCount int
			db.QueryRow("SELECT COUNT(*) FROM votes WHERE square = ?", square).Scan(&voteCount)

			var userVoted bool
			db.QueryRow("SELECT EXISTS(SELECT 1 FROM votes WHERE square = ? AND username = ?)", square, m.user.Username).Scan(&userVoted)

			voted := ""
			if userVoted {
				voted = " ✓"
			}

			line := fmt.Sprintf("%s [%d/%d votes]%s", square, voteCount, votesNeeded, voted)

			if i == m.selected {
				b.WriteString(selectedStyle.Render("→ " + line))
			} else {
				b.WriteString(itemStyle.Render("  " + line))
			}
			b.WriteString("\n")
		}

		b.WriteString(fmt.Sprintf("\n%d active users in the last hour", len(activeUsers)))
	}

	return b.String()
}

func (m model) renderLeaderboard() string {
	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("170")).Padding(1, 0)

	var b strings.Builder
	b.WriteString(titleStyle.Render("🏆 Leaderboard 🏆"))
	b.WriteString("\n\n")

	type leaderEntry struct {
		username string
		bingos   int
		squares  int
	}

	var entries []leaderEntry

	rows, err := db.Query("SELECT username, public_key, card FROM users")

	if err != nil {
		log.Printf("Error querying users: %v", err)
		return b.String()
	}
	defer rows.Close()

	for rows.Next() {
		var username, publicKey, cardJSON string
		if err := rows.Scan(&username, &publicKey, &cardJSON); err != nil {
			continue
		}

		var card []string
		json.Unmarshal([]byte(cardJSON), &card)

		user := &User{Username: username, PublicKey: publicKey, Card: card}
		bingos := checkBingos(user)
		squares := countCompletedSquares(user)
		entries = append(entries, leaderEntry{username, bingos, squares})
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].bingos != entries[j].bingos {
			return entries[i].bingos > entries[j].bingos
		}
		return entries[i].squares > entries[j].squares
	})

	for i, entry := range entries {
		rank := fmt.Sprintf("%d.", i+1)
		line := fmt.Sprintf("%-4s %-20s %d bingo(s), %d square(s)", rank, entry.username, entry.bingos, entry.squares)

		if entry.username == m.user.Username {
			style := lipgloss.NewStyle().Foreground(lipgloss.Color("170")).Bold(true)
			b.WriteString(style.Render(line))
		} else {
			b.WriteString(line)
		}
		b.WriteString("\n")
	}

	return b.String()
}

func (m model) renderFooter() string {
	footerStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("241"))
	return footerStyle.Render("[c] Card  [v] Vote  [l] Leaderboard  [q] Quit")
}

// Helper functions
func wrapText(text string, width int) string {
	if len(text) <= width {
		return text
	}

	words := strings.Fields(text)
	var lines []string
	var currentLine string

	for _, word := range words {
		if len(currentLine)+len(word)+1 <= width {
			if currentLine != "" {
				currentLine += " "
			}
			currentLine += word
		} else {
			if currentLine != "" {
				lines = append(lines, currentLine)
			}
			currentLine = word
		}
	}

	if currentLine != "" {
		lines = append(lines, currentLine)
	}

	return strings.Join(lines, "\n")
}

func getAllSquares() []string {

	var available []string
	completedSquares := getCompletedSquares()

	for _, square := range bingoSquares {
		if square != "" && !completedSquares[square] {
			available = append(available, square)
		}
	}

	return available
}

func getCompletedSquares() map[string]bool {
	completed := make(map[string]bool)

	rows, err := db.Query("SELECT square FROM completed_squares")
	if err != nil {
		log.Printf("Error querying completed squares: %v", err)
		return completed
	}
	defer rows.Close()

	for rows.Next() {
		var square string
		if err := rows.Scan(&square); err == nil {
			completed[square] = true
		}
	}

	return completed
}

func getActiveUsers() []*User {

	cutoff := time.Now().Add(-activeWindow)
	var active []*User

	rows, err := db.Query("SELECT username, public_key, card, last_seen FROM users WHERE last_seen > ?", cutoff)
	if err != nil {
		log.Printf("Error querying active users: %v", err)
		return active
	}
	defer rows.Close()

	for rows.Next() {
		var username, publicKey, cardJSON string
		var lastSeen time.Time
		if err := rows.Scan(&username, &publicKey, &cardJSON, &lastSeen); err != nil {
			continue
		}

		var card []string
		json.Unmarshal([]byte(cardJSON), &card)

		user := &User{
			Username:  username,
			PublicKey: publicKey,
			Card:      card,
			LastSeen:  lastSeen,
		}
		active = append(active, user)
	}

	return active
}

func checkBingos(user *User) int {
	completedSquares := getCompletedSquares()
	count := 0

	// Check rows
	for i := range cardSize {
		bingo := true
		for j := range cardSize {
			idx := i*cardSize + j
			if idx == 12 {
				continue
			}
			if !completedSquares[user.Card[idx]] {
				bingo = false
				break
			}
		}
		if bingo {
			count++
		}
	}

	// Check columns
	for j := range cardSize {
		bingo := true
		for i := range cardSize {
			idx := i*cardSize + j
			if idx == 12 {
				continue
			}
			if !completedSquares[user.Card[idx]] {
				bingo = false
				break
			}
		}
		if bingo {
			count++
		}
	}

	// Check diagonals
	bingo := true
	for i := range cardSize {
		idx := i*cardSize + i
		if idx == 12 {
			continue
		}
		if !completedSquares[user.Card[idx]] {
			bingo = false
			break
		}
	}
	if bingo {
		count++
	}

	bingo = true
	for i := range cardSize {
		idx := i*cardSize + (cardSize - 1 - i)
		if idx == 12 {
			continue
		}
		if !completedSquares[user.Card[idx]] {
			bingo = false
			break
		}
	}
	if bingo {
		count++
	}

	return count
}

func countCompletedSquares(user *User) int {
	completedSquares := getCompletedSquares()
	count := 0
	for _, square := range user.Card {
		if square != "" && completedSquares[square] {
			count++
		}
	}
	return count
}

func generateCard(squares []string) []string {
	card := make([]string, cardSize*cardSize)

	// Shuffle and take first 24 squares (25 - 1 for free space)
	shuffled := make([]string, len(squares))
	copy(shuffled, squares)
	rand.Shuffle(len(shuffled), func(i, j int) {
		shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
	})

	idx := 0
	for i := range cardSize * cardSize {
		if i == 12 { // Center free space
			card[i] = ""
		} else {
			card[i] = shuffled[idx]
			idx++
		}
	}

	return card
}

func loadBingoSquares() error {
	file, err := os.Open(bingoFile)
	if err != nil {
		return err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" {
			bingoSquares = append(bingoSquares, line)
		}
	}

	if len(bingoSquares) < 24 {
		return fmt.Errorf("need at least 24 bingo squares, found %d", len(bingoSquares))
	}

	return scanner.Err()
}

func initDatabase() error {
	var err error
	db, err = sql.Open("sqlite3", dbFile)
	if err != nil {
		return err
	}

	// Create tables
	schema := `
	CREATE TABLE IF NOT EXISTS users (
		username TEXT PRIMARY KEY,
		public_key TEXT UNIQUE NOT NULL,
		card TEXT NOT NULL,
		last_seen DATETIME NOT NULL
	);

	CREATE TABLE IF NOT EXISTS completed_squares (
		square TEXT PRIMARY KEY
	);

	CREATE TABLE IF NOT EXISTS votes (
		square TEXT NOT NULL,
		username TEXT NOT NULL,
		PRIMARY KEY (square, username),
		FOREIGN KEY (username) REFERENCES users(username)
	);

	CREATE INDEX IF NOT EXISTS idx_users_public_key ON users(public_key);
	CREATE INDEX IF NOT EXISTS idx_users_last_seen ON users(last_seen);
	CREATE INDEX IF NOT EXISTS idx_votes_square ON votes(square);
	`

	_, err = db.Exec(schema)
	return err
}

func publicKeyToString(key ssh.PublicKey) string {
	hash := sha256.Sum256(key.Marshal())
	return hex.EncodeToString(hash[:])
}

func getOrCreateUser(s ssh.Session) (*User, bool, error) {
	pubKey := s.PublicKey()
	if pubKey == nil {
		return nil, false, fmt.Errorf("no public key")
	}

	keyStr := publicKeyToString(pubKey)

	// Check if user exists by public key
	var username, cardJSON string
	var lastSeen time.Time
	err := db.QueryRow("SELECT username, card, last_seen FROM users WHERE public_key = ?", keyStr).Scan(&username, &cardJSON, &lastSeen)

	if err == nil {
		// User exists, update last_seen
		_, err = db.Exec("UPDATE users SET last_seen = ? WHERE public_key = ?", time.Now(), keyStr)
		if err != nil {
			return nil, false, err
		}

		var card []string
		json.Unmarshal([]byte(cardJSON), &card)

		user := &User{
			Username:  username,
			PublicKey: keyStr,
			Card:      card,
			LastSeen:  time.Now(),
		}
		return user, false, nil
	}

	if err != sql.ErrNoRows {
		return nil, false, err
	}

	// New user - ask for username
	fmt.Fprintf(s, "Welcome to SSH Bingo! 🎲\n\n")
	fmt.Fprintf(s, "Enter a username: ")

	// Read username with echo enabled
	var newUsername string
	buffer := make([]byte, 1)
	for {
		n, err := s.Read(buffer)
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, false, fmt.Errorf("failed to read username: %v", err)
		}

		if n > 0 {
			char := buffer[0]

			// Handle newline/return
			if char == '\n' || char == '\r' {
				fmt.Fprintf(s, "\n")
				break
			}

			// Handle backspace
			if char == 127 || char == 8 {
				if len(newUsername) > 0 {
					newUsername = newUsername[:len(newUsername)-1]
					fmt.Fprintf(s, "\b \b") // Backspace, space, backspace
				}
				continue
			}

			// Regular character
			if char >= 32 && char <= 126 {
				newUsername += string(char)
				fmt.Fprintf(s, string(char)) // Echo the character
			}
		}
	}

	newUsername = strings.TrimSpace(newUsername)
	if newUsername == "" {
		return nil, false, fmt.Errorf("username cannot be empty")
	}

	// Check if username is taken
	var exists bool
	err = db.QueryRow("SELECT EXISTS(SELECT 1 FROM users WHERE username = ?)", newUsername).Scan(&exists)
	if err != nil {
		return nil, false, err
	}
	if exists {
		return nil, false, fmt.Errorf("username already taken")
	}

	card := generateCard(bingoSquares)
	cardBytes, _ := json.Marshal(card)

	_, err = db.Exec("INSERT INTO users (username, public_key, card, last_seen) VALUES (?, ?, ?, ?)",
		newUsername, keyStr, string(cardBytes), time.Now())
	if err != nil {
		return nil, false, err
	}

	user := &User{
		Username:  newUsername,
		PublicKey: keyStr,
		Card:      card,
		LastSeen:  time.Now(),
	}

	return user, true, nil
}

func teaHandler(s ssh.Session) (tea.Model, []tea.ProgramOption) {
	user, isNew, err := getOrCreateUser(s)
	if err != nil {
		fmt.Fprintf(s, "Error: %v\n", err)
		s.Close()
		return nil, nil
	}

	if isNew {
		fmt.Fprintf(s, "\nWelcome, %s! Your bingo card has been generated.\n\n", user.Username)
		time.Sleep(1 * time.Second) // Brief pause to read message
	}

	_, _, active := s.Pty()
	if !active {
		fmt.Fprintf(s, "No PTY requested.\n")
		s.Close()
		return nil, nil
	}

	m := model{
		user: user,
		mode: "card",
	}

	return m, []tea.ProgramOption{
		tea.WithAltScreen(),
		tea.WithMouseCellMotion(),
		tea.WithInput(s),
		tea.WithOutput(s),
	}
}

func main() {
	// Initialize database
	if err := initDatabase(); err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}
	defer db.Close()

	// Load bingo squares
	if err := loadBingoSquares(); err != nil {
		log.Fatalf("Failed to load bingo squares: %v", err)
	}

	s, err := wish.NewServer(
		wish.WithAddress(fmt.Sprintf("%s:%d", host, port)),
		wish.WithHostKeyPath(".ssh/bingo_host_key"),
		wish.WithPublicKeyAuth(func(ctx ssh.Context, key ssh.PublicKey) bool {
			return true // Accept all public keys
		}),
		wish.WithMiddleware(
			bubbletea.Middleware(teaHandler),
		),
	)
	if err != nil {
		log.Fatalln(err)
	}

	log.Printf("Starting SSH Bingo server on %s:%d", host, port)
	if err = s.ListenAndServe(); err != nil {
		log.Fatalln(err)
	}
}
