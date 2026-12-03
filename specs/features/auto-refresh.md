# Auto-Refresh

This document specifies timeline auto-refresh patterns and goroutine lifecycle management.

---

## Overview

Timeline views auto-refresh periodically to show new posts:
- **Home timeline** - Refreshes every 10 seconds while visible
- **Global timeline** - Refreshes every 10 seconds while open
- **Notifications** - Refreshes every 30 seconds, also while hidden, for the unread badge
- **Thread view** - Refreshes on data changes
- Uses `isActive` flag and a tick generation (`tickGen`) to prevent goroutine leaks and duplicate ticker chains

---

## Refresh Configuration

### Constants

```go
const (
    // TimelineRefreshSeconds is the interval for auto-refreshing timeline views
    TimelineRefreshSeconds = 10

    // HomeTimelinePostLimit is the maximum number of posts to load
    HomeTimelinePostLimit = 50
)
```

---

## Active State Pattern

### Model Structure

```go
type Model struct {
    // ... other fields
    isActive      bool // Track if this view is currently visible
    tickerRunning bool // A refresh tick is pending or its load is in flight (one ticker chain at a time)
    tickGen       int  // Incremented on (de)activation; ticks of an older generation are dropped
}
```

### Initialization

```go
func InitialModel(...) Model {
    return Model{
        isActive: false, // Start inactive
        // ...
    }
}
```

### Init Command

```go
func (m Model) Init() tea.Cmd {
    // Don't start any commands here - model starts inactive
    // ActivateViewMsg handler will load data and start ticker
    return nil
}
```

---

## View Activation

### Targeted Messages

`ActivateViewMsg` and `DeactivateViewMsg` carry the view they are meant for, so a message only wakes the view that actually becomes visible:

```go
type ViewID int

const (
    ViewAll ViewID = iota // zero value: addresses every view (used by tests)
    ViewHome
    ViewMyPosts
    ViewGlobal
    ViewNotifications
    ViewThread
)

type ActivateViewMsg struct{ View ViewID }
func (m ActivateViewMsg) For(v ViewID) bool { return m.View == ViewAll || m.View == v }

type DeactivateViewMsg struct{ View ViewID }
func (m DeactivateViewMsg) For(v ViewID) bool { return m.View == ViewAll || m.View == v }
```

SuperTUI routes both messages to the home timeline, my posts, global posts and notifications models (and thread view); each model returns early unless `msg.For(<its ViewID>)`. At login only `ViewHome` and `ViewNotifications` are activated; the global timeline loads when it is opened and gets `DeactivateViewMsg{View: ViewGlobal}` when the user leaves it.

### ActivateViewMsg

```go
case common.ActivateViewMsg:
    if !msg.For(common.ViewHome) {
        return m, nil
    }
    m.isActive = true
    // A new generation drops ticks still pending from an earlier activation
    m.tickGen++
    if len(m.Posts) > 0 {
        // Posts already loaded — just start the refresh ticker
        m.tickerRunning = true
        return m, tickRefresh(m.tickGen)
    }
    // First activation — load data first, tick will be scheduled when data arrives
    m.tickerRunning = false
    return m, loadHomePosts(m.AccountId)
```

### DeactivateViewMsg

```go
case common.DeactivateViewMsg:
    if !msg.For(common.ViewHome) {
        return m, nil
    }
    m.isActive = false
    m.tickerRunning = false
    m.tickGen++
    return m, nil
```

---

## Ticker Pattern

### Tick Message

```go
type refreshTickMsg struct{ gen int }
```

### Tick Command

```go
func tickRefresh(gen int) tea.Cmd {
    return tea.Tick(common.TimelineRefreshSeconds*time.Second, func(t time.Time) tea.Msg {
        return refreshTickMsg{gen: gen}
    })
}
```

### Tick Handler

```go
case refreshTickMsg:
    // Drop ticks of an earlier activation and stop when inactive
    if !m.isActive || msg.gen != m.tickGen {
        return m, nil
    }
    // The tick is consumed; postsLoadedMsg schedules the next one
    m.tickerRunning = false
    return m, loadHomePosts(m.AccountId)
```

Resetting `tickerRunning` when the tick is consumed is what keeps the chain going: if it stayed `true`, `postsLoadedMsg` would not schedule the next tick and the view would stop refreshing after the first refresh.

---

## Data Loading Flow

### Load Command

```go
func loadHomePosts(accountId uuid.UUID) tea.Cmd {
    return func() tea.Msg {
        database := db.GetDB()
        err, posts := database.ReadHomeTimelinePosts(accountId, common.HomeTimelinePostLimit)
        if err != nil {
            log.Printf("Failed to load home timeline: %v", err)
            return postsLoadedMsg{posts: []domain.HomePost{}}
        }
        return postsLoadedMsg{posts: *posts}
    }
}
```

### Data Loaded Handler

```go
case postsLoadedMsg:
    m.Posts = msg.posts
    // Keep selection within bounds
    if m.Selected >= len(m.Posts) {
        m.Selected = max(0, len(m.Posts)-1)
    }
    m.Offset = m.Selected

    // Schedule next tick AFTER data loads (only if active and no tick pending)
    if m.isActive && !m.tickerRunning {
        m.tickerRunning = true
        return m, tickRefresh(m.tickGen)
    }
    return m, nil
```

---

## Refresh Sequence

### Complete Flow

```
1. User navigates to home timeline
2. SuperTUI sends ActivateViewMsg{View: ViewHome}
3. Model sets isActive = true, increments tickGen
4. Model returns loadHomePosts() command
5. Data loads, postsLoadedMsg received
6. Model updates Posts
7. Model returns tickRefresh(tickGen) command (if isActive and no tick pending)
8. After 10 seconds, refreshTickMsg received
9. If isActive and gen == tickGen, clear tickerRunning and goto step 4; else stop
10. User navigates away
11. SuperTUI sends DeactivateViewMsg{View: ViewHome}
12. Model sets isActive = false, increments tickGen
13. Next refreshTickMsg does nothing (breaks chain); a pending tick from before a
    quick re-activation is dropped because its gen is outdated
```

### Diagram

```
          ActivateViewMsg
                │
                ▼
         isActive = true
                │
                ▼
        loadHomePosts() ◄────────┐
                │                │
                ▼                │
        postsLoadedMsg           │
                │                │
          ┌─────┴─────┐          │
          │ isActive? │          │
          └─────┬─────┘          │
                │                │
         true   │   false        │
                ▼                │
        tickRefresh()            │
                │                │
          (10 seconds)           │
                │                │
                ▼                │
        refreshTickMsg           │
                │                │
    ┌───────────┴───────────┐    │
    │ isActive && gen ok?   │    │
    └───────────┬───────────┘    │
                │                │
         true   │   false        │
                │     │          │
                │     ▼          │
                │   (stop)       │
                │                │
                └────────────────┘

     DeactivateViewMsg
            │
            ▼
     isActive = false, tickGen++
            │
            ▼
     (chain breaks at next tick)
```

---

## Manual Refresh

### UpdateNoteList

When notes are created/updated, force refresh:

```go
case common.SessionState:
    if msg == common.UpdateNoteList {
        return m, loadHomePosts(m.AccountId)
    }
    return m, nil
```

---

## Goroutine Safety

### Why isActive Matters

Without `isActive` check:
- User navigates to home timeline → ticker starts
- User navigates to settings → ticker continues
- User returns to home timeline → second ticker starts
- Result: Multiple overlapping tickers (goroutine leak)

With `isActive` check:
- User navigates away → `isActive = false`
- Next tick sees `isActive = false` → chain breaks
- User returns → fresh ticker starts
- Result: Single ticker at a time

With `tickGen`:
- User leaves and returns within 10 seconds → the old tick is still pending
- Activation increments `tickGen`, so the old tick no longer matches and is dropped
- Result: no second chain even on quick view switches

With targeted messages:
- Activating one view no longer wakes every timeline (the global timeline does not load at login or while hidden)

### Best Practices

| Do | Don't |
|----|-------|
| Start ticker on ActivateViewMsg | Start ticker in Init() |
| Check isActive before scheduling | Always schedule next tick |
| Check `msg.For(<ViewID>)` on (de)activation | React to every ActivateViewMsg |
| Tag ticks with `tickGen`, drop stale ones | Assume only one tick is pending |
| Use single ticker chain | Use go func() with for loop |
| Break chain when inactive | Use explicit goroutine stop |

---

## Thread View Refresh

### On Like/Update

Thread view refreshes when notes change:

```go
case common.SessionState:
    if msg == common.UpdateNoteList && m.isActive && m.ParentURI != "" {
        // Store selection to restore after reload
        m.pendingSelection = m.Selected
        m.pendingOffset = m.Offset
        // Reload thread
        return m, loadThread(m.ParentURI)
    }
    return m, nil
```

### Selection Preservation

```go
case threadLoadedMsg:
    m.ParentPost = msg.parent
    m.Replies = msg.replies
    // Restore selection if pending
    if m.pendingSelection != -2 {
        if m.pendingSelection >= -1 && m.pendingSelection < len(m.Replies) {
            m.Selected = m.pendingSelection
            m.Offset = m.pendingOffset
        }
        m.pendingSelection = -2 // Clear pending
    }
```

---

## Views Using Auto-Refresh

| View | Auto-Refresh | Trigger |
|------|--------------|---------|
| Home Timeline | Yes (10s) | Ticker |
| Global Timeline | Yes (10s, while open) | Ticker |
| My Posts | On activation / change | ActivateViewMsg, UpdateNoteList |
| Thread View | On change | UpdateNoteList |
| Followers | No | Manual |
| Following | No | Manual |
| Notifications | Yes (30s, also while hidden, for the badge) | Ticker |

---

## Source Files

- `ui/hometimeline/hometimeline.go` - Primary auto-refresh implementation
- `ui/globalposts/globalposts.go` - Same pattern (`ViewGlobal`)
- `ui/notifications/notifications.go` - Badge refresh ticker (keeps running while hidden)
- `ui/myposts/notepager.go` - Reload on activation
- `ui/threadview/threadview.go` - On-change refresh
- `ui/common/layout.go` - `TimelineRefreshSeconds` constant
- `ui/common/commands.go` - `ViewID`, `ActivateViewMsg`, `DeactivateViewMsg`
