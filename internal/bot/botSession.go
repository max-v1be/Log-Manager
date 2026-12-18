package bot

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bwmarrin/discordgo"
)

// A pending event may be replaced by an identical one until the worker
// starts reading Discord. Changes during processing must enqueue a new pass
type eventQueue struct {
	mu      sync.Mutex
	jobs    chan event
	pending map[event]bool
	rescan  atomic.Bool
}

func newEventQueue(size int) *eventQueue {
	return &eventQueue{jobs: make(chan event, size), pending: make(map[event]bool)}
}

func (queue *eventQueue) enqueue(job event) {
	queue.mu.Lock()
	defer queue.mu.Unlock()
	if queue.pending[job] || queue.pending[event{guild: job.guild}] {
		return
	}
	select {
	case queue.jobs <- job:
		queue.pending[job] = true
	default:
		queue.rescan.Store(true)
	}
}

func (queue *eventQueue) start(job event) {
	queue.mu.Lock()
	delete(queue.pending, job)
	queue.mu.Unlock()
}

type entry struct {
	mu   sync.Mutex
	refs int
}

type Bot struct {
	api
	id        string
	mu        sync.Mutex
	locks     map[string]*entry
	expiry    map[string]time.Time
	slots     chan struct{}
	ticketKey []byte
}

// Keep the lock alive while another caller is waiting
func (bot *Bot) take(key string, try bool) (func(), bool) {
	bot.mu.Lock()
	item := bot.locks[key]
	if item == nil {
		item = &entry{}
		bot.locks[key] = item
	}

	if try && item.refs != 0 {
		bot.mu.Unlock()
		return nil, false
	}
	item.refs++
	bot.mu.Unlock()
	item.mu.Lock()
	return func() {
		item.mu.Unlock()
		bot.mu.Lock()
		item.refs--
		if item.refs == 0 {
			delete(bot.locks, key)
		}
		bot.mu.Unlock()
	}, true
}

func (bot *Bot) lock(key string) func() {
	done, _ := bot.take(key, false)
	return done
}

func (bot *Bot) tryLock(key string) (func(), bool) { return bot.take(key, true) }

// Reject duplicate actions until their tickets expire
func (bot *Bot) reserve(key string, seconds int) bool {
	bot.mu.Lock()
	defer bot.mu.Unlock()
	now := time.Now()
	if now.Before(bot.expiry[key]) {
		return false
	}

	if len(bot.expiry) >= 4096 {
		bot.prune(now)
	}

	if len(bot.expiry) >= 4096 {
		return false
	}
	bot.expiry[key] = now.Add(time.Duration(seconds) * time.Second)
	return true
}

func (bot *Bot) prune(now time.Time) {
	for key, until := range bot.expiry {
		if !now.Before(until) {
			delete(bot.expiry, key)
		}
	}
}

// Reject duplicate markers before decryption
func (bot *Bot) metadata(channel *discordgo.Channel, guildID string) (marker, error) {
	if channel == nil || channel.GuildID != guildID || channel.Type != 0 || !id(guildID) || !id(channel.ID) {
		return marker{}, drift
	}

	found := ""
	for _, line := range strings.Split(channel.Topic, "\n") {
		if !strings.HasPrefix(line, "logbot:") {
			continue
		}

		if found != "" {
			return marker{}, drift
		}
		found = line
	}

	if found == "" {
		return marker{}, drift
	}

	plain, err := bot.open(bot.id, guildID, found)
	if err != nil {
		return marker{}, drift
	}

	return parseMarker(plain, channel, guildID, bot.id)
}

// Run connects to Discord and drains outstanding work on cancellation
func Run(ctx context.Context, token string) error {
	return runAt(ctx, token, "https://discord.com/api/v10")
}

func runAt(ctx context.Context, token, base string) error {
	if strings.TrimSpace(token) == "" {
		return errors.New("DISCORD_TOKEN is required")
	}

	meta, err := parseMetadataKey(os.Getenv("LOG_METADATA_KEY"))
	if err != nil {
		return err
	}

	mac := hmac.New(sha256.New, meta)
	mac.Write([]byte("log-manager/v2/signing"))
	key := mac.Sum(nil)
	discordgo.APIVersion = "10"
	discordgo.EndpointGateway = base + "/gateway"
	discordgo.Logger = func(int, int, string, ...interface{}) {}
	session, err := discordgo.New("Bot " + token)
	if err != nil {
		return errors.New("Cannot initialize Discord session")
	}
	session.StateEnabled = false
	session.SyncEvents = true
	session.Identify.Intents = discordgo.IntentsGuilds | discordgo.IntentsGuildMembers
	// Leave headroom below 50 authenticated requests per second. Interaction
	// callbacks and edits have independent limits and short acknowledgement deadlines
	session.Client = newDiscordClient(22 * time.Millisecond)
	session.ShouldRetryOnRateLimit = false
	session.MaxRestRetries = 0
	bot := &Bot{
		api:    api{session: session, base: base, key: key, meta: meta},
		locks:  map[string]*entry{},
		expiry: map[string]time.Time{},
		slots:  make(chan struct{}, 16),
	}

	var me discordgo.User
	if err = bot.call(ctx, "GET", "/users/@me", nil, &me); err != nil {
		return err
	}

	if !id(me.ID) || !me.Bot {
		return drift
	}
	bot.id = me.ID
	bot.ticketKey = make([]byte, 32)
	rand.Read(bot.ticketKey)
	if err = bot.call(ctx, "PUT", "/applications/"+bot.id+"/commands", commandSet(), nil); err != nil {
		return err
	}

	life, cancel := context.WithCancel(ctx)
	defer cancel()
	queue := newEventQueue(64)
	responders := make(chan struct{}, 32)
	busyReplies := make(chan struct{}, 4)
	var workers sync.WaitGroup
	var gate sync.Mutex
	closing := false
	run := func(fn func()) {
		gate.Lock()
		if closing || life.Err() != nil {
			gate.Unlock()
			return
		}
		workers.Add(1)
		gate.Unlock()
		go func() { defer workers.Done(); fn() }()
	}
	session.AddHandler(func(_ *discordgo.Session, ready *discordgo.Ready) {
		slog.Info("Gateway ready", "guilds", len(ready.Guilds))
	})
	session.AddHandler(func(_ *discordgo.Session, update *discordgo.GuildCreate) {
		if update.Guild != nil && !update.Unavailable {
			queue.enqueue(event{guild: update.ID})
		}
	})
	session.AddHandler(func(_ *discordgo.Session, update *discordgo.GuildMemberRemove) {
		if update.Member != nil && update.User != nil {
			queue.enqueue(event{guild: update.GuildID, user: update.User.ID})
		}
	})
	session.AddHandler(func(_ *discordgo.Session, update *discordgo.ChannelUpdate) {
		if update.Channel == nil {
			return
		}

		metadata, err := bot.metadata(update.Channel, update.GuildID)
		if err == nil && metadata.kind == "log" && metadata.state == "ready" {
			queue.enqueue(event{guild: update.GuildID, channel: update.ID})
		}
	})
	session.AddHandler(func(_ *discordgo.Session, event *discordgo.Event) {
		interaction := gatewayInteraction(event)
		if interaction == nil || interaction.AppID != bot.id {
			return
		}
		select {
		case responders <- struct{}{}:
			run(func() {
				defer func() { <-responders }()
				ctx, done := context.WithTimeout(life, 3*time.Minute)
				defer done()
				bot.interact(ctx, interaction)
			})
		default:
			// Keep the synchronous Gateway reader responsive under overload
			select {
			case busyReplies <- struct{}{}:
				run(func() {
					defer func() { <-busyReplies }()
					ctx, done := context.WithTimeout(life, 2*time.Second)
					defer done()
					_ = bot.ack(ctx, interaction, 4, object{
						"content":          "The bot is busy. Try again shortly.",
						"flags":            64,
						"allowed_mentions": mentions,
					})
				})
			default:
				slog.Warn("Interaction queue full")
			}
		}
	})
	workers.Add(1)
	go func() {
		defer workers.Done()
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for life.Err() == nil {
			select {
			case <-life.Done():
				return
			case job := <-queue.jobs:
				queue.start(job)
				bot.reconcile(life, job)
				if queue.rescan.Swap(false) {
					bot.sweep(life)
				}

			case now := <-tick.C:
				bot.mu.Lock()
				bot.prune(now)
				bot.mu.Unlock()
			}
		}
	}()
	// Skip the blocking handshake if a stop arrived during command registration
	opened := false
	if ctx.Err() == nil {
		err = session.Open()
		opened = err == nil
	}
	if opened {
		<-ctx.Done()
	}
	gate.Lock()
	closing = true
	gate.Unlock()
	cancel()
	if opened {
		_ = session.Close()
	}
	workers.Wait()
	if err != nil {
		return errors.New("Discord Gateway connection failed. Check credentials and Server Members Intent.")
	}

	return nil
}
