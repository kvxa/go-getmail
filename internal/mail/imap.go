package mail

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	imap "github.com/emersion/go-imap"
	idle "github.com/emersion/go-imap-idle"
	client "github.com/emersion/go-imap/client"
	"golang.org/x/oauth2"
	"golang.org/x/sync/errgroup"

	"github.com/kvxa/go-getmail/internal/filter"
	"github.com/kvxa/go-getmail/internal/oauth"
)

// ServerConn manages an IMAP endpoint's credentials and active session.
type ServerConn struct {
	Server   string
	Username string
	Password string
	Provider string
	OAuth    oauth.Params
	Mailbox  string

	account  *Account
	imapconn *client.Client
	tokensrc oauth2.TokenSource
}

func (s *ServerConn) effectiveOAuthParams() oauth.Params {
	p := s.OAuth
	if p.Provider == "" {
		p.Provider = s.Provider
	}
	if p.Username == "" {
		p.Username = s.Username
	}
	return p
}

func (s *ServerConn) resolveTokenSource(ctx context.Context) (oauth2.TokenSource, error) {
	if s.tokensrc != nil {
		return s.tokensrc, nil
	}
	params := s.effectiveOAuthParams()
	if s.account != nil {
		ts, err := s.account.sharedTokenSource(ctx, params)
		if err != nil {
			return nil, err
		}
		s.tokensrc = ts
		return ts, nil
	}
	ts, err := oauth.NewManagedTokenSource(ctx, params)
	if err != nil {
		return nil, err
	}
	s.tokensrc = ts
	return ts, nil
}

// AuthenticateClient authenticates an already-connected IMAP client using XOAUTH2 or LOGIN.
func (s *ServerConn) AuthenticateClient(ctx context.Context, con *client.Client) error {
	params := s.effectiveOAuthParams()
	if strings.TrimSpace(params.Provider) == "" {
		return con.Login(s.Username, s.Password)
	}

	ts, err := s.resolveTokenSource(ctx)
	if err != nil {
		return err
	}
	tok, err := ts.Token()
	if err != nil {
		return err
	}

	xclient := oauth.NewXOAuth2Client(s.Username, tok.AccessToken)
	if err := con.Authenticate(xclient); err != nil {
		if managed, ok := ts.(*oauth.ManagedTokenSource); ok {
			managed.InvalidateAccessToken(tok.AccessToken)
		}
		return xclient.WrapAuthError(err)
	}
	return nil
}

// SetTokenSource overrides the OAuth2 TokenSource used by s.
func (s *ServerConn) SetTokenSource(ts oauth2.TokenSource) {
	s.tokensrc = ts
}

// Probe dials, authenticates, selects the configured mailbox (read-only), and logs out.
func (s *ServerConn) Probe(ctx context.Context) error {
	con, err := defaultDialAndAuth(ctx, s)
	if err != nil {
		return err
	}
	mailbox := strings.TrimSpace(s.Mailbox)
	if mailbox == "" {
		mailbox = "INBOX"
	}
	if _, err := con.Select(mailbox, true); err != nil {
		_ = con.Logout()
		_ = con.Terminate()
		return err
	}
	return con.Logout()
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
	params := s.effectiveOAuthParams()
	var accessToken string
	var ts oauth2.TokenSource
	if strings.TrimSpace(params.Provider) != "" {
		var err error
		ts, err = s.resolveTokenSource(ctx)
		if err != nil {
			return nil, err
		}
		tok, err := ts.Token()
		if err != nil {
			return nil, err
		}
		accessToken = tok.AccessToken
	}

	con, err := client.DialTLS(s.Server, nil)
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(params.Provider) != "" {
		xclient := oauth.NewXOAuth2Client(s.Username, accessToken)
		if authErr := con.Authenticate(xclient); authErr != nil {
			if managed, ok := ts.(*oauth.ManagedTokenSource); ok {
				managed.InvalidateAccessToken(accessToken)
			}
			err = xclient.WrapAuthError(authErr)
		}
	} else {
		err = con.Login(s.Username, s.Password)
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

const defaultIdleLogoutTimeout = 4 * time.Minute

func (s *fetchSource) initIDLE() error {
	update, err := s.selectIDLE()
	if err != nil {
		return err
	}
	updates := make(chan client.Update, 32)
	updates <- update

	s.idle = idle.NewClient(s.idleconn)
	if s.account != nil && s.account.idleLogoutTimeout > 0 {
		s.idle.LogoutTimeout = s.account.idleLogoutTimeout
	} else {
		s.idle.LogoutTimeout = defaultIdleLogoutTimeout
	}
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
	con := s.idleconn
	s.idleconn = nil
	select {
	case <-con.LoggedOut():
		return con.Terminate()
	default:
		return con.Logout()
	}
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
		plans := make([]forwardPlan, 0, len(candidates))
		for _, uid := range candidates {
			plans = append(plans, forwardPlan{
				uid:          uid,
				imapMailbox:  a.Target.Mailbox,
				sourceAction: filter.SourceActionDefault,
			})
		}
		return a.executeForwardPlans(plans)
	}
	return a.handleWithFilterRules(candidates)
}

type forwardPlan struct {
	uid            uint32
	imapMailbox    string
	smtpRecipients []string
	sourceAction   filter.SourceAction
	archiveMailbox string
}

type forwardResult struct {
	uid            uint32
	loopSuppressed bool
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
		forwardPlans   []forwardPlan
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
			imapBox := decision.TargetMailbox
			smtpTo := decision.ForwardTo
			if imapBox == "" && len(smtpTo) == 0 && a.hasTargetIMAP() {
				imapBox = a.Target.Mailbox
			}
			forwardPlans = append(forwardPlans, forwardPlan{
				uid:            msg.Uid,
				imapMailbox:    imapBox,
				smtpRecipients: smtpTo,
				sourceAction:   decision.SourceAction,
				archiveMailbox: decision.ArchiveMailbox,
			})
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

	if len(forwardPlans) > 0 {
		if err := a.executeForwardPlans(forwardPlans); err != nil {
			return err
		}
	}

	a.log().Info("Message handling finished")
	return nil
}

func (a *Account) executeForwardPlans(plans []forwardPlan) error {
	if len(plans) == 0 {
		return nil
	}

	uids := make([]uint32, 0, len(plans))
	planByUID := make(map[uint32]forwardPlan, len(plans))
	var needsIMAP, needsSMTP bool
	for _, p := range plans {
		if p.imapMailbox == "" && len(p.smtpRecipients) == 0 {
			return fmt.Errorf("forward plan for message %d has neither Target.IMAP mailbox nor ForwardTo recipients", p.uid)
		}
		if p.imapMailbox != "" {
			needsIMAP = true
		}
		if len(p.smtpRecipients) > 0 {
			needsSMTP = true
		}
		uids = append(uids, p.uid)
		planByUID[p.uid] = p
	}

	if needsIMAP {
		if !a.hasTargetIMAP() {
			return errors.New("Target.IMAP.Server is not configured")
		}
		if err := a.Target.openIMAP(); err != nil {
			a.log().Warnf("Target connection failed: %v", err)
			return err
		}
		defer func() { _ = a.Target.closeIMAP() }()
	}

	var smtpSess *smtpSession
	if needsSMTP {
		if !a.hasSourceSMTP() {
			return errors.New("Source.SMTP.Server is not configured")
		}
		var err error
		smtpSess, err = a.SMTP.openSession()
		if err != nil {
			a.log().Warnf("Source SMTP connection failed: %v", err)
			return err
		}
		defer func() { _ = smtpSess.close() }()
	}

	bodySection, err := imap.ParseBodySectionName("BODY.PEEK[]")
	if err != nil {
		return err
	}

	messages := make(chan *imap.Message, 100)
	processed := make(chan forwardResult, 100)

	var (
		forwardedUIDs  []uint32
		suppressedUIDs []uint32
		collectDone    = make(chan struct{})
	)
	go func() {
		defer close(collectDone)
		for res := range processed {
			if res.loopSuppressed {
				suppressedUIDs = append(suppressedUIDs, res.uid)
			} else {
				forwardedUIDs = append(forwardedUIDs, res.uid)
			}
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
		return a.deliverMessages(messages, bodySection, planByUID, needsIMAP, smtpSess, processed)
	})

	transferErr := g.Wait()
	<-collectDone

	if len(suppressedUIDs) > 0 {
		a.skipped.MarkSkipped(suppressedUIDs...)
	}

	if len(forwardedUIDs) > 0 {
		cleanErr := a.applyPostForwardSourceActions(forwardedUIDs, planByUID)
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

func (a *Account) deliverMessages(
	messages <-chan *imap.Message,
	section *imap.BodySectionName,
	planByUID map[uint32]forwardPlan,
	needsIMAP bool,
	smtpSess *smtpSession,
	processed chan<- forwardResult,
) error {
	defer close(processed)

	var defaultIMAPMailbox string
	ensuredMailboxes := make(map[string]bool)
	if needsIMAP {
		defaultStatus, err := a.Target.selectIMAP()
		if err != nil {
			return err
		}
		defaultIMAPMailbox = defaultStatus.Name
		ensuredMailboxes[defaultStatus.Name] = true
		ensuredMailboxes[a.Target.Mailbox] = true
	}

	for msg := range messages {
		a.log().Infof("Handling message: %d", msg.Uid)

		if hasDeletedFlag(msg.Flags) {
			a.log().Infof("Ignoring deleted message: %d", msg.Uid)
			continue
		}

		plan, ok := planByUID[msg.Uid]
		if !ok {
			continue
		}

		body := msg.GetBody(section)
		if body == nil {
			continue
		}

		var rawBytes []byte
		if len(plan.smtpRecipients) > 0 {
			var err error
			rawBytes, err = io.ReadAll(body)
			if err != nil {
				return err
			}
		}

		if plan.imapMailbox != "" {
			flags := sanitizeForwardFlags(msg.Flags)
			destMailbox := plan.imapMailbox
			if destMailbox == a.Target.Mailbox && defaultIMAPMailbox != "" {
				destMailbox = defaultIMAPMailbox
			}
			if !ensuredMailboxes[destMailbox] {
				if err := a.Target.ensureMailboxExists(destMailbox); err != nil {
					return err
				}
				ensuredMailboxes[destMailbox] = true
			}

			deliveryDate := time.Now()
			if a.PreserveInternalDate && !msg.InternalDate.IsZero() {
				deliveryDate = msg.InternalDate
			}

			appendLiteral := body
			if rawBytes != nil {
				appendLiteral = bytes.NewReader(rawBytes)
			}

			a.log().Infof("Storing message %d into %s", msg.Uid, destMailbox)
			if err := a.Target.imapconn.Append(destMailbox, flags, deliveryDate, appendLiteral); err != nil {
				return err
			}
		}

		var loopSuppressed bool
		if len(plan.smtpRecipients) > 0 {
			var err error
			loopSuppressed, err = smtpSess.forwardMessage(msg.Uid, rawBytes, plan.smtpRecipients, time.Now())
			if err != nil {
				return err
			}
		}

		if loopSuppressed && plan.imapMailbox == "" {
			processed <- forwardResult{uid: msg.Uid, loopSuppressed: true}
			continue
		}

		a.AddMessagesTotal(1)
		a.addActionCount(filter.ActionForward, 1)
		processed <- forwardResult{uid: msg.Uid}
	}

	return nil
}

func (a *Account) applyPostForwardSourceActions(uids []uint32, planByUID map[uint32]forwardPlan) error {
	var (
		keepUIDs     []uint32
		deleteUIDs   []uint32
		archiveByBox = make(map[string][]uint32)
	)

	for _, uid := range uids {
		plan := planByUID[uid]
		action := plan.sourceAction
		if action == filter.SourceActionDefault {
			if a.DeleteSource {
				action = filter.SourceActionDelete
			} else {
				action = filter.SourceActionArchive
			}
		}

		switch action {
		case filter.SourceActionKeep:
			keepUIDs = append(keepUIDs, uid)
		case filter.SourceActionDelete:
			deleteUIDs = append(deleteUIDs, uid)
		case filter.SourceActionArchive:
			archBox := plan.archiveMailbox
			if archBox == "" {
				archBox = a.ArchiveMailbox
			}
			archiveByBox[archBox] = append(archiveByBox[archBox], uid)
		}
	}

	if len(keepUIDs) > 0 {
		a.skipped.MarkSkipped(keepUIDs...)
		a.log().Infof("Kept %d forwarded messages in source mailbox", len(keepUIDs))
	}
	for archBox, group := range archiveByBox {
		if err := a.Source.moveUIDsWithAutoCreate(group, archBox); err != nil {
			return err
		}
	}
	if len(deleteUIDs) > 0 {
		if err := a.Source.deleteAndExpungeUIDs(deleteUIDs); err != nil {
			return err
		}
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
