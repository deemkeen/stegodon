# TUI Architecture

This document specifies the Terminal User Interface (TUI) architecture, including the BubbleTea MVC pattern, session state management, and view switching.

---

## Overview

Stegodon's TUI is built with [BubbleTea](https://charm.land/bubbletea/v2), a Go framework based on The Elm Architecture (Model-View-Update). The main orchestrator (`supertui.go`) coordinates 13 distinct views, handling navigation, message routing, and lifecycle management.

---

## BubbleTea MVC Pattern

### Model-View-Update Cycle

```
┌─────────────────────────────────────────────────────────────┐
│                      BubbleTea Runtime                       │
├─────────────────────────────────────────────────────────────┤
│                                                              │
│    ┌──────────┐      ┌──────────┐      ┌──────────┐         │
│    │  Model   │─────►│  Update  │─────►│   View   │         │
│    │  (State) │      │  (Logic) │      │ (Render) │         │
│    └──────────┘      └──────────┘      └──────────┘         │
│         ▲                  │                  │              │
│         │                  │                  │              │
│         │    tea.Cmd       │    string        │              │
│         └──────────────────┘                  ▼              │
│                                          Terminal            │
│                                                              │
└─────────────────────────────────────────────────────────────┘
```

### Core Interface

Each view implements the BubbleTea `Model` interface:

```go
type Model interface {
    Init() tea.Cmd
    Update(tea.Msg) (Model, tea.Cmd)
    View() tea.View
}
```

| Method | Purpose |
|--------|---------|
| `Init()` | Return initial command (e.g., load data) |
| `Update(msg)` | Handle input, return new state and commands |
| `View()` | Render current state to string |

---

## Main Model Structure

The `MainModel` in `supertui.go` orchestrates all views:

```go
type MainModel struct {
    // View models
    Header            header.Model
    WriteNote         writenote.Model
    CreateUser        createuser.Model
    MyPosts           myposts.Model
    HomeTimeline      hometimeline.Model
    FollowUser        followuser.Model
    Followers         followers.Model
    Following         following.Model
    LocalUsers        localusers.Model
    AdminPanel        admin.Model
    RelayManagement   relay.Model
    DeleteAccount     deleteaccount.Model
    ThreadView        threadview.Model
    Notifications     notifications.Model

    // State
    Account           *domain.Account
    SessionState      common.SessionState
    PreviousState     common.SessionState
    Terminal          util.TerminalInfo

    // Dependencies
    Conf              *util.Config
    LocalDomain       string
}
```

---

## Session State

Session state determines which view is active:

```go
type SessionState uint

const (
    CreateNoteView      SessionState = iota  // 0 - Default/compose
    HomeTimelineView                         // 1 - Combined timeline
    MyPostsView                              // 2 - User's own posts
    GlobalPostsView                          // 3 - Global timeline
    CreateUserView                           // 4 - First-time username
    UpdateNoteList                           // 5 - Internal refresh signal
    FollowUserView                           // 6 - Follow remote users
    FollowersView                            // 7 - View followers
    FollowingView                            // 8 - View following
    LocalUsersView                           // 9 - Browse local users
    AdminPanelView                           // 10 - Admin user management
    RelayManagementView                      // 11 - Admin relay control
    AccountSettingsView                      // 12 - Account settings
    ThreadView                               // 13 - Thread/conversation
    NotificationsView                        // 14 - Notifications center
    ProfileView                              // 15 - User profile (NOT in Tab cycle)
    TermsAcceptanceView                      // 16 - Terms acceptance
)
```

**Note:** `ProfileView` is NOT part of the Tab navigation cycle. It is accessed by pressing Enter on users in Followers/Following/LocalUsers views, and users return to their previous view by pressing Esc.

### State Transitions

```
┌─────────────────────────────────────────────────────────────┐
│                    View Navigation                           │
├─────────────────────────────────────────────────────────────┤
│                                                              │
│   CreateNoteView ◄──Tab──► HomeTimelineView ◄──Tab──►       │
│         │                        │                           │
│         │                        │ Tab                       │
│         │                        ▼                           │
│   MyPostsView ◄──Tab──► FollowUserView ◄──Tab──►            │
│         │                        │                           │
│         │                        │ Tab                       │
│         │                        ▼                           │
│   FollowersView ◄──Tab──► FollowingView ◄──Tab──►           │
│         │                        │                           │
│         │                        │ Tab                       │
│         │                        ▼                           │
│   LocalUsersView ◄──Tab──► DeleteAccountView ◄──Tab──► ...  │
│                                                              │
│   Special: Ctrl+N → NotificationsView (from anywhere)       │
│   Special: Enter → ThreadView (from timeline views)         │
│   Special: Enter → ProfileView (from relationship views)    │
│   Special: Esc → Return to PreviousState/ReturnView         │
│                                                              │
└─────────────────────────────────────────────────────────────┘
```

---

## View Switching

### Tab Navigation

The main navigation cycle is controlled by Tab/Shift+Tab:

```go
func getNextView(currentState SessionState) SessionState {
    switch currentState {
    case CreateNoteView:
        return HomeTimelineView
    case HomeTimelineView:
        return MyPostsView
    case MyPostsView:
        return FollowUserView
    case FollowUserView:
        return FollowersView
    case FollowersView:
        return FollowingView
    case FollowingView:
        return LocalUsersView
    case LocalUsersView:
        return DeleteAccountView
    // ... continues through all navigable views
    }
}
```

### Profile Navigation Pattern

ProfileView uses a special `ReturnView` mechanism for context-aware navigation:

```
Followers/Following/LocalUsers → (Enter on user) → ProfileView
                                                         │
                                                    (Esc pressed)
                                                         │
                                                         ▼
                                               Return to ReturnView
```

Unlike Tab navigation, ProfileView tracks where the user came from and returns there on Esc. This is implemented via the `ReturnView` field which stores the source `SessionState`.

### Activation/Deactivation Messages

Views receive lifecycle messages for resource management:

```go
// Sent when view becomes active; View names the target (ViewHome, ViewMyPosts,
// ViewGlobal, ViewNotifications, ViewThread; zero value ViewAll = every view)
type ActivateViewMsg struct{ View ViewID }

// Sent when view becomes inactive
type DeactivateViewMsg struct{ View ViewID }
```

Each model only reacts to messages addressed to it (`msg.For(...)`), so activating one view does not make the other timelines load. At login only the home timeline and notifications are activated; the global timeline loads when it is opened.

This pattern prevents goroutine leaks in auto-refresh views. Ticks carry a generation (`tickGen`, bumped on every (de)activation) so a tick left over from an earlier activation cannot start a second chain:

```go
func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
    switch msg := msg.(type) {
    case common.ActivateViewMsg:
        if !msg.For(common.ViewHome) {
            return m, nil
        }
        m.isActive = true
        m.tickGen++
        return m, loadData() // dataLoadedMsg schedules tickRefresh(m.tickGen)
    case common.DeactivateViewMsg:
        if !msg.For(common.ViewHome) {
            return m, nil
        }
        m.isActive = false
        m.tickGen++
        return m, nil  // Stop refresh ticker
    case refreshTickMsg:
        if !m.isActive || msg.gen != m.tickGen {
            return m, nil  // Inactive or stale tick: don't restart
        }
        m.tickerRunning = false
        return m, loadData()
    }
}
```

---

## Message Routing

The main `Update()` method routes messages to views:

```go
func (m MainModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
    var cmds []tea.Cmd

    switch msg := msg.(type) {
    case tea.KeyPressMsg:
        // Global key handling (Tab, Ctrl+N, Ctrl+C)
        switch msg.String() {
        case "tab":
            // Switch to next view
        case "shift+tab":
            // Switch to previous view
        case "ctrl+n":
            // Open notifications
        case "ctrl+c":
            // Quit application
        }

    case tea.WindowSizeMsg:
        // Handle terminal resize
        m.Terminal.Width = msg.Width
        m.Terminal.Height = msg.Height
    }

    // Route to active view only
    switch m.SessionState {
    case CreateNoteView:
        m.WriteNote, cmd = m.WriteNote.Update(msg)
    case HomeTimelineView:
        m.HomeTimeline, cmd = m.HomeTimeline.Update(msg)
    // ... other views
    }

    return m, tea.Batch(cmds...)
}
```

### Message Types

| Message | Purpose |
|---------|---------|
| `tea.KeyPressMsg` | Keyboard input |
| `tea.WindowSizeMsg` | Terminal resize |
| `common.EditNoteMsg` | Switch to edit mode |
| `common.DeleteNoteMsg` | Note was deleted |
| `common.ReplyToNoteMsg` | Switch to reply mode |
| `common.ViewThreadMsg` | Open thread view |
| `common.LikeNoteMsg` | Like/unlike a note |
| `notesLoadedMsg` | Notes finished loading |
| `refreshTickMsg` | Auto-refresh timer tick |
| `searchResultsMsg` | FTS5 search results loaded |
| `searchDebounceMsg` | Debounce tick for search input |

---

## View Rendering

The main `View()` method composes the final output:

```go
func (m MainModel) View() tea.View {
    var view string

    // Handle special states
    if m.SessionState == CreateUserView {
        return m.CreateUser.ViewWithWidth(m.Terminal.Width, m.Terminal.Height)
    }

    // Standard layout with header
    header := m.Header.View()
    content := m.renderActiveView()

    return lipgloss.JoinVertical(lipgloss.Left, header, content)
}
```

### Layout Structure

```
┌─────────────────────────────────────────────────────────────┐
│ [stegodon] v1.4.3 | @username | 🔔 3                        │  Header
├─────────────────────────────────────────────────────────────┤
│                                                              │
│  ┌──────────────────┐  ┌────────────────────────────────┐   │
│  │                  │  │                                │   │
│  │   Left Panel    │  │        Right Panel             │   │
│  │   (Navigation)  │  │        (Content)               │   │
│  │                  │  │                                │   │
│  └──────────────────┘  └────────────────────────────────┘   │
│                                                              │
│  Hints: Tab: next • Shift+Tab: prev • Ctrl+N: notifications │
└─────────────────────────────────────────────────────────────┘
```

---

## Terminal Requirements

### Minimum Dimensions

```go
const (
    MinTermWidth  = 115
    MinTermHeight = 28
)
```

If terminal is too small, a warning is displayed instead of the TUI.

### Color Support

The application uses TrueColor (24-bit) profile for palette-independent rendering:

```go
p := tea.NewProgram(m,
    tea.WithFPS(30),
    tea.WithInput(in),
    tea.WithOutput(rw),               // repaintWriter bypasses cursed renderer
    tea.WithEnvironment(s.Environ()),
    tea.WithColorProfile(colorprofile.TrueColor),
    tea.WithWindowSize(pty.Window.Width, pty.Window.Height),
)
```

### Rendering

- 30 FPS rendering rate
- Alt-screen mode (preserves terminal history)
- Full-repaint via `repaintWriter` (workaround for cursed renderer artifacts over SSH)
- Synchronized output (BSU/ESU) to prevent tearing

---

## View Lifecycle

### Initialization Flow

```
SSH Connection
      │
      ▼
Account Lookup
      │
      ├── Account exists → HomeTimelineView
      └── No account → CreateUserView
            │
            ▼
      Username Selection
            │
            ▼
      Account Created → HomeTimelineView
```

### View Activation

```go
// When switching views
func switchToView(newState SessionState) tea.Cmd {
    return tea.Batch(
        func() tea.Msg { return common.DeactivateViewMsg{View: oldViewID} }, // Old view
        func() tea.Msg { return common.ActivateViewMsg{View: newViewID} },   // New view
    )
}
```

---

## Keyboard Shortcuts

### Global (All Views)

| Key | Action |
|-----|--------|
| `Tab` | Next view |
| `Shift+Tab` | Previous view |
| `Ctrl+N` | Notifications |
| `Ctrl+C` | Quit |

### Navigation Views

| Key | Action |
|-----|--------|
| `↑/k` | Move up |
| `↓/j` | Move down |
| `Enter` | Open/select |
| `Esc` | Go back |

### Content Views

| Key | Action |
|-----|--------|
| `l` | Like/unlike |
| `r` | Reply |
| `u` | Edit (own posts) |
| `d` | Delete (own posts) |

---

## Error Handling

Errors are displayed in the UI without crashing:

```go
type ErrMsg struct {
    Err error
}

func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
    switch msg := msg.(type) {
    case util.ErrMsg:
        m.Error = msg.Err.Error()
        return m, nil
    }
}
```

---

## Auto-Refresh Pattern

Views with real-time updates use a safe refresh pattern:

```go
type refreshTickMsg struct{ gen int }

func tickRefresh(gen int) tea.Cmd {
    return tea.Tick(common.TimelineRefreshSeconds*time.Second, func(t time.Time) tea.Msg {
        return refreshTickMsg{gen: gen}
    })
}

func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
    switch msg := msg.(type) {
    case refreshTickMsg:
        if !m.isActive || msg.gen != m.tickGen {
            return m, nil  // Stop ticker when inactive or the tick is stale
        }
        m.tickerRunning = false
        return m, loadData()  // the loaded message schedules tickRefresh(m.tickGen)
    }
}
```

This prevents goroutine leaks when users navigate away from auto-refreshing views. See [auto-refresh](../features/auto-refresh.md) for the full pattern.

---

## Dependencies

| Package | Purpose |
|---------|---------|
| `charm.land/bubbletea/v2` | TUI framework |
| `charm.land/bubbles/v2` | Input components (textinput, viewport) |
| `charm.land/lipgloss/v2` | Styling and layout |

---

## Source Files

- `ui/supertui.go` - Main model and orchestration
- `ui/supertui_test.go` - Tests
- `ui/common/commands.go` - Shared message types
- `ui/common/styles.go` - Shared styles
- `ui/common/layout.go` - Layout calculations
- `ui/header/header.go` - Navigation header
