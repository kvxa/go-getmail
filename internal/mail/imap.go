package mail

import (
	"context"
	"io"
	"strings"
	"time"

	imap "github.com/emersion/go-imap"
	idle "github.com/emersion/go-imap-idle"
	client "github.com/emersion/go-imap/client"
	"github.com/mback2k/go-modernauth"
	"github.com/mback2k/go-modernauth/hassmqtt"
	"golang.org/x/oauth2"
	"golang.org/x/sync/errgroup"

	"github.com/kvxa/go-getmail/internal/filter"
)

// ServerConn manages an IMAP endpoint's credentials and active session.
type ServerConn struct {
	Server   string
	Username string
	Password string
	Provider string
	Mailbox  string

	account  *Account
	imapconn *client.Client
	tokensrc oauth2.TokenSource
}

type fetchSource struct {
	ServerConn

	idleconn *client.Client
	idle     *idle.Client
	updates  chan client.Update
}

type fetchTarget struct {
	ServerConn
}

func defaultDialAndAuth(ctx context.Context, s *ServerConn) (*client.Client, error) {
	password := s.Password
	if s.Provider != "" {
		if s.tokensrc == nil {
			backend := hassmqtt.NewHassMqttAuthBackend(ctx, s.Username, s.account.mqttopts, s.account.mqttlock)
			s.tokensrc = modernauth.NewDeviceAuthTokenSource(ctx, s.Provider, backend)
		}
		tok, err := s.tokensrc.Token()
		if err != nil {
			return nil, err
		}
		password = tok.AccessToken
	}

	con, err := client.DialTLS(s.Server, nil)
	if err != nil {
		return nil, err
	}

	if s.Provider != "" {
		err = con.Authenticate(modernauth.NewXoauth2Client(s.Username, password))
	} else {
		err = con.Login(s.Username, password)
	}
	if err != nil {
		// Prevent leaking the open TLS connection when authentication fails.
		_ = con.Logout()
		_ = con.Terminate()
		return nil, err
	}

	return con, nil
}

func (s *ServerConn) open() (*client.Client, error) {
	dial := defaultDialAndAuth
	if s.account != nil && s.account.dialFn != nil {
		dial = s.account.dialFn
	}
	ctx := context.Background()
	if s.account != nil && s.account.ctx != nil {
		ctx = s.account.ctx
	}
	return dial(ctx, s)
}

func (s *ServerConn) openIMAP() error {
	con, err := s.open()
	if err != nil {
		return err
	}
	s.imapconn = con
	return nil
}

func (s *fetchSource) openIDLE() error {
	con, err := s.open()
	if err != nil {
		return err
	}
	s.idleconn = con
	return nil
}

func (s *ServerConn) selectIMAP() (*imap.MailboxStatus, error) {
	return s.imapconn.Select(s.Mailbox, false)
}

func (s *fetchSource) selectIDLE() (*client.MailboxUpdate, error) {
	status, err := s.idleconn.Select(s.Mailbox, true)
	return &client.MailboxUpdate{Mailbox: status}, err
}

func (s *fetchSource) initIDLE() error {
	update, err := s.selectIDLE()
	if err != nil {
		return err
	}
	updates := make(chan client.Update, 32)
	updates <- update

	s.idle = idle.NewClient(s.idleconn)
	s.idleconn.Updates = updates
	s.updates = updates
	return nil
}

func (s *ServerConn) closeIMAP() error {
	if s.imapconn == nil {
		return nil
	}
	defer func() {
		s.imapconn = nil
	}()
	return s.imapconn.Logout()
}

func (s *fetchSource) closeIDLE() error {
	if s.idleconn == nil {
		return nil
	}
	defer func() {
		s.idleconn = nil
	}()
	return s.idleconn.Logout()
}

// handle executes one full synchronization pass (Stage 1 IMAP SEARCH + Stage 2 YAML Rules).
func (a *Account) handle() error {
	prev := a.State()
	defer a.SetState(prev)
	a.SetState(HandlingState)

	a.log().Info("Begin handling")

	if err := a.Source.openIMAP(); err != nil {
		a.log().Warnf("Source connection failed: %v", err)
		return err
	}
	defer func() { _ = a.Source.closeIMAP() }()

	srcStatus, err := a.Source.selectIMAP()
	if err != nil {
		a.log().Warnf("Source mailbox select failed: %v", err)
		return err
	}
	if srcStatus.Messages < 1 {
		a.skipped.Reset()
		a.log().Info("Source mailbox empty, nothing to handle")
		return nil
	}
	a.skipped.SyncValidity(srcStatus.UidValidity)

	criteria, err := a.searchCfg.BuildCriteria(time.Now())
	if err != nil {
		return err
	}
	matchedUIDs, err := a.Source.imapconn.UidSearch(criteria)
	if err != nil {
		a.log().Warnf("Source IMAP SEARCH failed: %v", err)
		return err
	}

	candidates := a.skipped.FilterUnseen(matchedUIDs, a.searchCfg.IsEmpty())
	if len(candidates) == 0 {
		a.log().Info("No new matching messages to handle")
		return nil
	}

	if a.filterEngine == nil {
		return a.forwardCandidateUIDs(candidates, nil)
	}
	return a.handleWithFilterRules(candidates)
}

func (a *Account) handleWithFilterRules(candidates []uint32) error {
	headerSection, err := imap.ParseBodySectionName("BODY.PEEK[HEADER]")
	if err != nil {
		return err
	}

	seqset := seqSetFromUIDs(candidates)
	metaCh := make(chan *imap.Message, 64)
	fetchErrCh := make(chan error, 1)
	go func() {
		fetchErrCh <- a.Source.imapconn.UidFetch(seqset, []imap.FetchItem{
			imap.FetchUid,
			imap.FetchFlags,
			imap.FetchRFC822Size,
			headerSection.FetchItem(),
		}, metaCh)
	}()

	var (
		forwardUIDs    []uint32
		forwardTargets = make(map[uint32]string)
		skipUIDs       []uint32
		archiveGroups  = make(map[string][]uint32)
		ruleDeleteUIDs []uint32
	)

	for msg := range metaCh {
		if hasDeletedFlag(msg.Flags) {
			continue
		}
		var rawHeader []byte
		if lit := msg.GetBody(headerSection); lit != nil {
			rawHeader, _ = io.ReadAll(lit)
		}
		meta := filter.ParseMessageMeta(msg.Uid, msg.Size, msg.Flags, rawHeader)
		decision := a.filterEngine.Evaluate(meta)

		a.log().Infof("Filter decision for message %d: rule=%s action=%s", msg.Uid, decision.RuleName, decision.Action)

		switch decision.Action {
		case filter.ActionForward:
			targetBox := decision.TargetMailbox
			if targetBox == "" {
				targetBox = a.Target.Mailbox
			}
			forwardUIDs = append(forwardUIDs, msg.Uid)
			forwardTargets[msg.Uid] = targetBox
		case filter.ActionSkip:
			skipUIDs = append(skipUIDs, msg.Uid)
		case filter.ActionArchive:
			archBox := decision.ArchiveMailbox
			if archBox == "" {
				archBox = a.ArchiveMailbox
			}
			archiveGroups[archBox] = append(archiveGroups[archBox], msg.Uid)
		case filter.ActionDelete:
			ruleDeleteUIDs = append(ruleDeleteUIDs, msg.Uid)
		}
	}

	if err := <-fetchErrCh; err != nil {
		return err
	}

	if len(skipUIDs) > 0 {
		a.skipped.MarkSkipped(skipUIDs...)
		a.addActionCount(filter.ActionSkip, uint64(len(skipUIDs)))
		a.log().Infof("Skipped %d messages in place", len(skipUIDs))
	}

	for archBox, uids := range archiveGroups {
		if err := a.Source.moveUIDsWithAutoCreate(uids, archBox); err != nil {
			return err
		}
		a.addActionCount(filter.ActionArchive, uint64(len(uids)))
	}

	if len(ruleDeleteUIDs) > 0 {
		if err := a.Source.deleteAndExpungeUIDs(ruleDeleteUIDs); err != nil {
			return err
		}
		a.addActionCount(filter.ActionDelete, uint64(len(ruleDeleteUIDs)))
	}

	if len(forwardUIDs) > 0 {
		if err := a.forwardCandidateUIDs(forwardUIDs, forwardTargets); err != nil {
			return err
		}
	}

	a.log().Info("Message handling finished")
	return nil
}

func (a *Account) forwardCandidateUIDs(uids []uint32, targetMailboxes map[uint32]string) error {
	if len(uids) == 0 {
		return nil
	}

	if err := a.Target.openIMAP(); err != nil {
		a.log().Warnf("Target connection failed: %v", err)
		return err
	}
	defer func() { _ = a.Target.closeIMAP() }()

	bodySection, err := imap.ParseBodySectionName("BODY.PEEK[]")
	if err != nil {
		return err
	}

	messages := make(chan *imap.Message, 100)
	processed := make(chan uint32, 100)

	var (
		forwardedUIDs []uint32
		collectDone   = make(chan struct{})
	)
	go func() {
		defer close(collectDone)
		for uid := range processed {
			forwardedUIDs = append(forwardedUIDs, uid)
		}
	}()

	var g errgroup.Group
	g.Go(func() error {
		seqset := seqSetFromUIDs(uids)
		return a.Source.imapconn.UidFetch(seqset, []imap.FetchItem{
			imap.FetchUid,
			imap.FetchFlags,
			imap.FetchInternalDate,
			bodySection.FetchItem(),
		}, messages)
	})
	g.Go(func() error {
		return a.Target.storeMessages(messages, bodySection, targetMailboxes, processed)
	})

	transferErr := g.Wait()
	<-collectDone

	if len(forwardedUIDs) > 0 {
		cleanErr := a.Source.cleanForwardedUIDs(forwardedUIDs)
		if cleanErr != nil && transferErr == nil {
			transferErr = cleanErr
		}
	}

	if transferErr != nil {
		a.log().Warnf("Message handling failed: %v", transferErr)
		return transferErr
	}

	a.log().Info("Message forwarding finished")
	return nil
}

func (t *fetchTarget) storeMessages(
	messages <-chan *imap.Message,
	section *imap.BodySectionName,
	targetMailboxes map[uint32]string,
	processed chan<- uint32,
) error {
	defer close(processed)

	defaultStatus, err := t.selectIMAP()
	if err != nil {
		return err
	}

	ensuredMailboxes := map[string]bool{
		defaultStatus.Name: true,
		t.Mailbox:          true,
	}

	for msg := range messages {
		t.account.log().Infof("Handling message: %d", msg.Uid)

		if hasDeletedFlag(msg.Flags) {
			t.account.log().Infof("Ignoring deleted message: %d", msg.Uid)
			continue
		}

		flags := sanitizeForwardFlags(msg.Flags)
		destMailbox := defaultStatus.Name
		if targetMailboxes != nil {
			if custom := targetMailboxes[msg.Uid]; custom != "" {
				destMailbox = custom
			}
		}

		if !ensuredMailboxes[destMailbox] {
			if err := t.ensureMailboxExists(destMailbox); err != nil {
				return err
			}
			ensuredMailboxes[destMailbox] = true
		}

		deliveryDate := time.Now()
		if t.account.PreserveInternalDate && !msg.InternalDate.IsZero() {
			deliveryDate = msg.InternalDate
		}

		body := msg.GetBody(section)
		if body == nil {
			continue
		}

		t.account.log().Infof("Storing message %d into %s", msg.Uid, destMailbox)
		if err := t.imapconn.Append(destMailbox, flags, deliveryDate, body); err != nil {
			return err
		}

		t.account.AddMessagesTotal(1)
		t.account.addActionCount(filter.ActionForward, 1)
		processed <- msg.Uid
	}

	return nil
}

func (t *fetchTarget) ensureMailboxExists(mailbox string) error {
	_, err := t.imapconn.Status(mailbox, []imap.StatusItem{imap.StatusMessages})
	if err == nil {
		return nil
	}
	if !IsMissingMailboxError(err) {
		return err
	}
	t.account.log().Warnf("Target mailbox missing, creating %s", mailbox)
	if createErr := t.imapconn.Create(mailbox); createErr != nil && !IsMailboxExistsError(createErr) {
		return createErr
	}
	return nil
}

func (s *fetchSource) cleanForwardedUIDs(uids []uint32) error {
	if len(uids) == 0 {
		return nil
	}
	if !s.account.DeleteSource {
		return s.moveUIDsWithAutoCreate(uids, s.account.ArchiveMailbox)
	}
	return s.deleteAndExpungeUIDs(uids)
}

func (s *fetchSource) moveUIDsWithAutoCreate(uids []uint32, destMailbox string) error {
	if len(uids) == 0 {
		return nil
	}
	seqset := seqSetFromUIDs(uids)
	s.account.log().Infof("Archiving %d source messages to %s", len(uids), destMailbox)
	err := s.moveSeqSet(seqset, destMailbox)
	if err == nil {
		return nil
	}
	if !IsMissingMailboxError(err) {
		return err
	}

	s.account.log().Warnf("Archive mailbox missing, creating %s", destMailbox)
	if createErr := s.imapconn.Create(destMailbox); createErr != nil && !IsMailboxExistsError(createErr) {
		return createErr
	}
	return s.moveSeqSet(seqset, destMailbox)
}

func (s *fetchSource) moveSeqSet(seqset *imap.SeqSet, destMailbox string) error {
	err := s.imapconn.UidMove(seqset, destMailbox)
	if err == nil {
		return nil
	}
	if !strings.Contains(strings.ToLower(err.Error()), "move extension not supported") {
		return err
	}
	if err := s.imapconn.UidCopy(seqset, destMailbox); err != nil {
		return err
	}
	if err := s.imapconn.UidStore(seqset, imap.AddFlags, []interface{}{imap.DeletedFlag}, nil); err != nil {
		return err
	}
	return s.imapconn.Expunge(nil)
}

func (s *fetchSource) deleteAndExpungeUIDs(uids []uint32) error {
	if len(uids) == 0 {
		return nil
	}
	seqset := seqSetFromUIDs(uids)
	s.account.log().Infof("Deleting %d source messages", len(uids))
	if err := s.imapconn.UidStore(seqset, imap.AddFlags, []interface{}{imap.DeletedFlag}, nil); err != nil {
		return err
	}
	if err := s.imapconn.Expunge(nil); err != nil {
		s.account.log().Warnf("Message expunge failed: %v", err)
		return err
	}
	return nil
}

func seqSetFromUIDs(uids []uint32) *imap.SeqSet {
	seqset := new(imap.SeqSet)
	for _, uid := range uids {
		seqset.AddNum(uid)
	}
	return seqset
}

func hasDeletedFlag(flags []string) bool {
	for _, f := range flags {
		if strings.EqualFold(f, imap.DeletedFlag) {
			return true
		}
	}
	return false
}

func sanitizeForwardFlags(raw []string) []string {
	flags := make([]string, 0, len(raw))
	for _, flag := range raw {
		switch flag {
		case imap.DeletedFlag, imap.RecentFlag, imap.SeenFlag:
			continue
		default:
			flags = append(flags, flag)
		}
	}
	return flags
}

// IsMissingMailboxError detects IMAP server errors indicating a non-existent folder.
func IsMissingMailboxError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "does not exist") ||
		strings.Contains(msg, "not exist") ||
		strings.Contains(msg, "no such mailbox") ||
		strings.Contains(msg, "trycreate") ||
		strings.Contains(msg, "unknown mailbox") ||
		strings.Contains(msg, "unknown folder")
}

// IsMailboxExistsError detects IMAP server errors indicating a folder already exists.
func IsMailboxExistsError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "already exists") ||
		strings.Contains(msg, "mailbox exists") ||
		strings.Contains(msg, "folder exists")
}
