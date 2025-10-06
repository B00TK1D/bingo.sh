package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/ssh"
	"github.com/charmbracelet/wish"
	"github.com/charmbracelet/wish/bubbletea"
)

const (
	dbFile       = "bingo_data.json"
	bingoFile    = "bingo.txt"
	host         = "0.0.0.0"
	port         = 23234
	cardSize     = 5
	activeWindow = 1 * time.Hour
)

// Data structures
type User struct {
	Username  string    `json:"username"`
	PublicKey string    `json:"public_key"`
	Card      []string  `json:"card"`
	LastSeen  time.Time `json:"last_seen"`
}

type SquareVote struct {
	Voters map[string]bool `json:"voters"`
}

type GameState struct {
	Users            map[string]*User       `json:"users"`
	CompletedSquares map[string]bool        `json:"completed_squares"`
	Votes            map[string]*SquareVote `json:"votes"`
	mu               sync.RWMutex
}

var gameState = &GameState{
	Users:            make(map[string]*User),
	CompletedSquares: make(map[string]bool),
	Votes:            make(map[string]*SquareVote),
}

var bingoSquares []string

// Model for the TUI
type model struct {
	user     *User
	state    *GameState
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
				availableSquares := getAllSquares(m.state)
				if m.selected < len(availableSquares)-1 {
					m.selected++
					m.viewport.SetContent(m.renderView())
				}
			}
		case "enter", " ":
			if m.mode == "vote" {
				availableSquares := getAllSquares(m.state)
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

	func() {
		m.state.mu.Lock()
		defer m.state.mu.Unlock()

		if _, exists := m.state.Votes[square]; !exists {
			m.state.Votes[square] = &SquareVote{Voters: make(map[string]bool)}
		}

		_, votedYes := m.state.Votes[square].Voters[m.user.Username]
		if votedYes {
			delete(m.state.Votes[square].Voters, m.user.Username)
		} else {
			m.state.Votes[square].Voters[m.user.Username] = true
		}
	}()

	activeUsers := getActiveUsers(m.state)

	votesNeeded := len(activeUsers)/2 + 1

	func() {
		m.state.mu.Lock()
		defer m.state.mu.Unlock()

		if len(m.state.Votes[square].Voters) >= votesNeeded {
			m.state.CompletedSquares[square] = true
		}

	}()

	// Save outside the lock to prevent deadlock
	saveGameState()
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
				if m.state.CompletedSquares[square] {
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

	bingos := checkBingos(m.user, m.state)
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

	availableSquares := getAllSquares(m.state)
	activeUsers := getActiveUsers(m.state)
	votesNeeded := len(activeUsers)/2 + 1

	if len(availableSquares) == 0 {
		b.WriteString(itemStyle.Render("No squares available to vote on!"))
	} else {
		for i, square := range availableSquares {
			votes := 0
			if v, exists := m.state.Votes[square]; exists {
				votes = len(v.Voters)
			}

			voted := ""
			if v, exists := m.state.Votes[square]; exists && v.Voters[m.user.Username] {
				voted = " ✓"
			}

			line := fmt.Sprintf("%s [%d/%d votes]%s", square, votes, votesNeeded, voted)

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
	m.state.mu.RLock()
	for _, user := range m.state.Users {
		bingos := checkBingos(user, m.state)
		entries = append(entries, leaderEntry{user.Username, bingos, countCompletedSquares(user, m.state)})
	}
	m.state.mu.RUnlock()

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

func getAllSquares(state *GameState) []string {
	state.mu.RLock()
	defer state.mu.RUnlock()

	var available []string
	seen := make(map[string]bool)

	for _, square := range bingoSquares {
		if square != "" && !state.CompletedSquares[square] && !seen[square] {
			available = append(available, square)
			seen[square] = true
		}
	}

	return available
}

func getActiveUsers(state *GameState) []*User {
	state.mu.RLock()
	defer state.mu.RUnlock()

	cutoff := time.Now().Add(-activeWindow)
	var active []*User

	for _, user := range state.Users {
		if user.LastSeen.After(cutoff) {
			active = append(active, user)
		}
	}

	return active
}

func checkBingos(user *User, state *GameState) int {
	state.mu.RLock()
	defer state.mu.RUnlock()

	count := 0

	// Check rows
	for i := range cardSize {
		bingo := true
		for j := range cardSize {
			idx := i*cardSize + j
			if idx == 12 {
				continue
			}
			if !state.CompletedSquares[user.Card[idx]] {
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
			if !state.CompletedSquares[user.Card[idx]] {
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
		if !state.CompletedSquares[user.Card[idx]] {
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
		if !state.CompletedSquares[user.Card[idx]] {
			bingo = false
			break
		}
	}
	if bingo {
		count++
	}

	return count
}

func countCompletedSquares(user *User, state *GameState) int {
	count := 0
	for _, square := range user.Card {
		if square != "" && state.CompletedSquares[square] {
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

func loadGameState() error {
	data, err := os.ReadFile(dbFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	return json.Unmarshal(data, gameState)
}

func saveGameState() error {
	gameState.mu.RLock()
	data, err := json.MarshalIndent(gameState, "", "  ")
	gameState.mu.RUnlock()

	if err != nil {
		return err
	}

	return os.WriteFile(dbFile, data, 0644)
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

	gameState.mu.Lock()

	// Check if user exists by public key
	for _, user := range gameState.Users {
		if user.PublicKey == keyStr {
			user.LastSeen = time.Now()
			gameState.mu.Unlock()
			saveGameState()
			return user, false, nil
		}
	}

	// New user - ask for username
	gameState.mu.Unlock()

	fmt.Fprintf(s, "Welcome to SSH Bingo! 🎲\n\n")
	fmt.Fprintf(s, "Enter a username: ")

	// Read username with echo enabled
	var username string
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
				if len(username) > 0 {
					username = username[:len(username)-1]
					fmt.Fprintf(s, "\b \b") // Backspace, space, backspace
				}
				continue
			}

			// Regular character
			if char >= 32 && char <= 126 {
				username += string(char)
				fmt.Fprintf(s, string(char)) // Echo the character
			}
		}
	}

	username = strings.TrimSpace(username)
	if username == "" {
		return nil, false, fmt.Errorf("username cannot be empty")
	}

	gameState.mu.Lock()

	// Check if username is taken
	for _, user := range gameState.Users {
		if user.Username == username {
			gameState.mu.Unlock()
			return nil, false, fmt.Errorf("username already taken")
		}
	}

	user := &User{
		Username:  username,
		PublicKey: keyStr,
		Card:      generateCard(bingoSquares),
		LastSeen:  time.Now(),
	}

	gameState.Users[keyStr] = user
	gameState.mu.Unlock()

	saveGameState()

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
		user:  user,
		state: gameState,
		mode:  "card",
	}

	return m, []tea.ProgramOption{
		tea.WithAltScreen(),
		tea.WithMouseCellMotion(),
		tea.WithInput(s),
		tea.WithOutput(s),
	}
}

func main() {
	// Load bingo squares
	if err := loadBingoSquares(); err != nil {
		log.Fatalf("Failed to load bingo squares: %v", err)
	}

	// Load game state
	if err := loadGameState(); err != nil {
		log.Printf("Failed to load game state: %v", err)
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
