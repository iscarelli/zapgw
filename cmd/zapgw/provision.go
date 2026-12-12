// Subcommands that WRITE configuration: `zapgw provision instancia`,
// `zapgw provision consumidor` and `zapgw instance rotate` (which
// swaps an existing instance's secrets, without recreating it — the slug
// is immutable).
//
// WHY THIS EXISTS INSTEAD OF A RAW INSERT: the instance's six sensitive
// fields are ENCRYPTED at rest (internal/config/crypto.go). Writing
// directly to SQLite records plain text where the gateway expects
// encrypted data, and the error does not show up at startup — it shows
// up at send time, in production, with the customer on the other end.
//
// SECRETS DO NOT COME THROUGH A FLAG. A flag shows up in any machine
// user's `ps` and stays in the shell history; an environment variable
// does not. Whichever are missing are generated here, and the command
// says WHICH ones it generated — never the value, with TWO named
// exceptions: a randomly generated `verify_token` and `segredo_entrega`
// are printed, because they are SHARED and without them the instance is
// born impossible to finish setting up. The whole reason is in
// `printSharedSecrets` (T-052).
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/iscarelli/zapgw/internal/config"
	"github.com/iscarelli/zapgw/internal/meta"
	"github.com/iscarelli/zapgw/internal/outbound"
)

// environment is the environment-variable read, injectable for testing. In
// production it is always os.Getenv.
type environment func(name string) string

// dispatch runs the subcommand requested in `args` (which is
// os.Args[1:]).
//
// An UNKNOWN subcommand is an error, never "start the server anyway": a
// typo in `zapgw provisonar` that started the gateway would leave whoever
// typed it thinking they had provisioned something. With NO argument at
// all the binary starts the server — or opens the menu, if there is a
// terminal on both sides (menu.go, T-082) —, and that is decided in
// main(), not here.
func dispatch(args []string, out io.Writer, env environment) error {
	if len(args) == 0 {
		return errors.New("zapgw: missing subcommand (provision | smoke | diagnostics |" +
			" instance | consumer | state | template | transit | log | lost | version)")
	}
	switch args[0] {
	case "provisionar":
		// T-220: the Portuguese spelling is RETIRED — refuse instead of
		// dispatching, naming the English one. T-245 later closed the
		// sub-verbs the same way — see instanceCommand's "listar" case.
		return oldVerbRefused("provisionar", "provision")
	case "provision":
		return provision(args[1:], out, env)
	case "fumaca":
		// T-220: the Portuguese spelling is RETIRED — see the "provisionar"
		// case above.
		return oldVerbRefused("fumaca", "smoke")
	case "smoke":
		// T-214: the English pair of "fumaca" — silent, this IS the name
		// being migrated TO.
		return smoke(args[1:], out, env)
	case "diagnostico":
		// T-109: READ-ONLY — does not send, does not activate, does not
		// write to the database. See diagnostics.go for why it is not
		// the same path as fumaca.
		//
		// T-220: the Portuguese spelling is RETIRED — see the "provisionar"
		// case above.
		return oldVerbRefused("diagnostico", "diagnostics")
	case "diagnostics":
		return diagnose(args[1:], out, env)
	case "instancia":
		// T-220: the Portuguese spelling is RETIRED — see the "provisionar"
		// case above.
		return oldVerbRefused("instancia", "instance")
	case "instance":
		return instanceCommand(args[1:], out, env)
	case "consumidor":
		// T-055: rotating a consumer's token and seeing who has access
		// to what. Until this task, revoking a consumer's token required
		// a DELETE by hand in the production SQLite — and the gap only
		// showed up during a leak incident.
		//
		// T-220: the Portuguese spelling is RETIRED — see the "provisionar"
		// case above.
		return oldVerbRefused("consumidor", "consumer")
	case "consumer":
		return consumerCommand(args[1:], out, env)
	case "estado":
		// T-035: state (active/paused) + per-instance counters, with the
		// permanent-loss alarm highlighted. See state.go.
		//
		// T-245: the Portuguese spelling is RETIRED — see the
		// "provisionar" case above.
		return oldVerbRefused("estado", "state")
	case "state":
		return stateCommand(args[1:], out, env)
	case "template":
		// T-036: registering a template through the local store, without
		// requiring a consumer token or assembling JSON on the command
		// line. See template.go.
		return templateCommand(args[1:], out, env)
	case "transito":
		// T-246: the Portuguese spelling is RETIRED — see the
		// "provisionar" case above.
		return oldVerbRefused("transito", "transit")
	case "transit":
		// T-091: "did this message pass through here?" without storing
		// the phone number in plain text nor the content. See
		// transit.go.
		return transitCommand(args[1:], out, env)
	case "perdidas":
		// T-246: the Portuguese spelling is RETIRED — see the
		// "provisionar" case above.
		return oldVerbRefused("perdidas", "lost")
	case "lost":
		// The failover post-mortem: what the node that fell had and
		// never replicated. Read-only, and it deliberately does NOT use
		// OpenStore — see internal/config/forensics.go,
		// openReadOnly.
		return lostCommand(args[1:], out, env)
	case "log":
		// T-093: the last 200 transit rows, then it keeps showing what
		// arrives, until you quit with Ctrl-C. See log.go.
		return logCommand(args[1:], out, env)
	case "versao":
		// T-246: the Portuguese spelling is RETIRED — see the
		// "provisionar" case above.
		return oldVerbRefused("versao", "version")
	case "version":
		// Does not use `env`: the version comes from the BUILD
		// (-ldflags), never from the environment nor the database. See
		// the `version` var in main.go.
		return versionCommand(out)
	case "menu":
		// T-089 (the owner's decision, 2026-07-29, reaffirming T-082):
		// "menu" is NOT a subcommand and never will be. This `case`
		// exists ONLY to TEACH the error — it does NOT call menu(...)
		// and does NOT go into the "conheco" list of the `default` right
		// below, because it is not a real subcommand.
		//
		// WHY THERE IS NO SECOND PATH TO THE SCREEN: an invocable name
		// can be put in a script and lock up waiting for input -- and it
		// is the ONLY way to punch through the TTY guard
		// (shouldOpenMenu, menu.go), which would stop being structural
		// (guaranteed by impossibility) and would start depending on
		// diligence (someone remembering not to call `zapgw menu` in a
		// script). An earlier version of this task created the
		// subcommand with that guard working and it was REJECTED anyway
		// -- see docs/IMPLANTACAO.md, "O menu" section, and T-082's
		// changelog entry (2026-07-28 20:56). Do not reopen this.
		return fmt.Errorf("zapgw: there is no \"menu\" subcommand -- the interactive screen opens with zapgw" +
			" with no argument at all, in a terminal. there is no \"menu\" subcommand because an" +
			" invocable name could be put in a script and lock up waiting for input, punching through the guard" +
			" that only lets the menu open with no argument and with a terminal on both sides")
	default:
		return fmt.Errorf("zapgw: unknown subcommand %q (I know: provision, smoke, diagnostics,"+
			" instance, consumer, state, template, transit, log, lost, version)", args[0])
	}
}

func instanceCommand(args []string, out io.Writer, env environment) error {
	if len(args) == 0 {
		return errors.New("zapgw: instance what? (list | show | rotate |" +
			" reopen-enrollment | pause | remove | register |" +
			" deregister | pin | copy-profile)")
	}
	switch args[0] {
	case "listar":
		// T-245: the Portuguese spelling is RETIRED — see dispatch's
		// "provisionar" case for why the same shape applies here, one
		// level below the top-level verbs T-220 already closed.
		return oldVerbRefused("listar", "list")
	case "list":
		return listInstances(args[1:], out, env)
	case "mostrar":
		// T-245: the Portuguese spelling is RETIRED — see the "listar"
		// case above.
		return oldVerbRefused("mostrar", "show")
	case "show":
		return showInstance(args[1:], out, env)
	case "rotacionar":
		// T-245: the Portuguese spelling is RETIRED — see the "listar"
		// case above.
		return oldVerbRefused("rotacionar", "rotate")
	case "rotate":
		return rotateInstance(args[1:], out, env)
	case "reabrir-cadastro":
		// T-079: giving the consumer back the right to write their own
		// configuration. Without this command, a consumer stuck with the
		// wrong credential = an UPDATE by hand in the production SQLite.
		//
		// T-245: the Portuguese spelling is RETIRED — see the "listar"
		// case above.
		return oldVerbRefused("reabrir-cadastro", "reopen-enrollment")
	case "reopen-enrollment":
		return reopenEnrollment(args[1:], out, env)
	case "pausar":
		// T-048: bringing it down without deleting it. It is the
		// mandatory step before removing, and the only one of the two
		// that has an undo.
		//
		// T-245: the Portuguese spelling is RETIRED — see the "listar"
		// case above.
		return oldVerbRefused("pausar", "pause")
	case "pause":
		return pauseInstance(args[1:], out, env)
	case "remover":
		// T-245: the Portuguese spelling is RETIRED — see the "listar"
		// case above.
		return oldVerbRefused("remover", "remove")
	case "remove":
		return removeInstance(args[1:], out, env)
	case "registrar":
		// T-151: turns on the number's two-step verification with Meta.
		// Provisioning only — see the header of
		// internal/meta/registration.go.
		//
		// T-245: the Portuguese spelling is RETIRED — see the "listar"
		// case above.
		return oldVerbRefused("registrar", "register")
	case "register":
		return registerInstance(args[1:], out, env)
	case "desregistrar":
		// T-151: takes the number OFF the air in production, at Meta.
		// The same confirmation pattern as `remove`.
		//
		// T-245: the Portuguese spelling is RETIRED — see the "listar"
		// case above.
		return oldVerbRefused("desregistrar", "deregister")
	case "deregister":
		return deregisterInstance(args[1:], out, env)
	case "copy-profile":
		// T-275: copies the business profile of another number onto an
		// instance (e.g. the old number, after a swap).
		return copyProfile(args[1:], out, env)
	case "pin":
		// T-151: swaps the two-step verification PIN of a number ALREADY
		// registered.
		return changeInstancePin(args[1:], out, env)
	default:
		return fmt.Errorf("zapgw: don't know how to do %q with an instance (I know: list, show,"+
			" rotate, reopen-enrollment, pause, remove,"+
			" register, deregister, pin, copy-profile)", args[0])
	}
}

// consumerCommand is `instanceCommand`'s pair for this gateway's OTHER
// credential: the token a consumer system uses to call /v1/messages.
//
// WHY IT EXISTS (T-055): until 2026-07-28 the CLI only knew how to
// CREATE a consumer. On the day a consumer token leaked, the two possible
// ways out were creating a second consumer while leaving the exposed
// token valid, or deleting the row by hand with sqlite3 inside the
// production CT — which is what happened, under time pressure, and
// sqlite3 wasn't even installed there.
func consumerCommand(args []string, out io.Writer, env environment) error {
	if len(args) == 0 {
		return errors.New("zapgw: consumer what? (list | rotate)")
	}
	switch args[0] {
	case "listar":
		// T-245: the Portuguese spelling is RETIRED — see instanceCommand's
		// "listar" case.
		return oldVerbRefused("listar", "list")
	case "list":
		return listConsumers(args[1:], out, env)
	case "rotacionar":
		// T-245: the Portuguese spelling is RETIRED — see instanceCommand's
		// "listar" case.
		return oldVerbRefused("rotacionar", "rotate")
	case "rotate":
		return rotateConsumer(args[1:], out, env)
	default:
		return fmt.Errorf("zapgw: don't know how to do %q with a consumer (I know: list, rotate)", args[0])
	}
}

// --- Reading: seeing the state without opening SQLite by hand ---------------------
//
// NOTHING IS DECRYPTED in these two commands. Of the six encrypted
// fields, only whether they are recorded comes out, and the question is
// answered against the recorded column (config.Store.ListInstances) —
// decrypting only to throw it away would create a window with the secret
// in plain text in a read command's memory, with no use for it at all.
//
// The side effect is what matters most during an incident: both keep
// working with the WRONG encryption key, which is exactly when seeing the
// system's state matters most.

// stateOf is the same word across EVERY surface of this gateway: "ativa"
// and "pausada" are what whoever operates it looks for, and two spellings
// would make a `grep pausada` lie.
//
// The word lives in config.StateOf since T-060, no longer here: the GET
// /v1/estado route (internal/outbound/state_handler.go) publishes the
// SAME state to the consumer, and a copy of the function there would
// start lying the day either one gained a third state.
func stateOf(r config.InstanceSummary) string {
	return config.StateOf(r)
}

// presence writes the six fields as `name=sim|nao`.
//
// The name=value pair, and not a bare "sim" column, because this output
// is read by people in a hurry and by `grep`: `instancia listar | grep
// callback_url=nao` answers "who doesn't deliver?" without counting
// columns. And every token of the same field has the same width, so the
// rows stay aligned.
func presence(r config.InstanceSummary) []string {
	var parts []string
	for _, c := range r.Encrypted {
		value := "nao"
		if c.Registered {
			value = "sim"
		}
		parts = append(parts, c.Name+"="+value)
	}
	return parts
}

// windowAsText describes, for whoever OPERATES it, the window in which
// the consumer can register their Meta credentials (T-079).
//
// THE VERDICT COMES FROM THE SAME FUNCTION THAT DECIDES (config.WindowFrom
// / Janela.Open), never from a computation written here: two
// computations would diverge, and the symptom would be this screen saying
// "open" about a window that is rejecting writes — the worst possible
// outcome, because it sends the owner to look for the defect in the
// consumer.
//
// AND IT SAYS THE ENTIRE COMMAND when it is closed: whoever reads this
// line is helping a stuck consumer, and "reopen the window" with no
// command next to it is exactly how the answer turns into SQL by hand
// (what T-048 existed to kill).
func windowAsText(r config.InstanceSummary, now time.Time) string {
	j := config.WindowFrom(r.RegisteredAt)
	if j.OpenedAt.IsZero() {
		return "OPEN — the consumer has not registered anything yet;" +
			" the " + config.RegistrationWindow.String() + " start at their FIRST insertion, not now"
	}
	if j.IsOpen(now) {
		return "OPEN until " + j.ClosesAt.UTC().Format(time.RFC3339) +
			" (consumer's first insertion at " + j.OpenedAt.UTC().Format(time.RFC3339) + ")"
	}
	return "CLOSED since " + j.ClosesAt.UTC().Format(time.RFC3339) +
		" — the consumer gets 409 when registering. To reopen:" +
		"  zapgw instance reopen-enrollment --slug " + r.Slug + " --confirmo " + r.Slug
}

// absenceNote explains the TWO fields whose emptiness is a legitimate
// state, and not a gap. Without the note, a "nao" column on screen looks
// like a defect and someone is going to "fix" an instance that is
// correct.
var absenceNote = map[string]string{
	"callback_url": "SEND-only instance: the gateway does not deliver to anyone what Meta sends here",
	"bundle_ca":    "no anchor of its own: delivery uses the system's CA store, and verification stays STRICT",
	// The two below entered in T-079, and their note matters more than
	// the other two: since the instance started being born with ONLY THE
	// SLUG, `nao` here is the NORMAL state of a freshly created
	// instance — the consumer hasn't registered yet. Without this line,
	// the owner reads "app_secret=nao" as a defect and goes fix an
	// instance that is correct (or, worse, types in the consumer's
	// credential, which he does not have and should not have).
	"app_secret":  "the CONSUMER has not registered their Meta yet (POST /v1/cadastro) — normal on a freshly created instance",
	"token_envio": "the CONSUMER has not registered their Meta yet (POST /v1/cadastro) — normal on a freshly created instance",
}

func listInstances(args []string, out io.Writer, env environment) error {
	fs := flag.NewFlagSet("instance list", flag.ContinueOnError)
	fs.SetOutput(out)
	if keepGoing, err := parseFlags(fs, args); err != nil || !keepGoing {
		return err
	}

	store, err := openStore(env)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	list, err := store.ListInstances()
	if err != nil {
		return fmt.Errorf("zapgw: list instances: %w", err)
	}
	if len(list) == 0 {
		// An empty output cannot be told apart from "the command didn't
		// run", and on a freshly created database that doubt costs a
		// pointless investigation.
		fmt.Fprintf(out, "no instance registered in this database.\n")
		return nil
	}

	// tabwriter because the aligned column is what makes the list
	// readable at a glance — and "at a glance" is the only way this
	// output will ever be read.
	tab := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	// T-103: TYPE goes right next to STATE, not at the end — without
	// it, an instagram instance shows up with
	// NUMBER/PHONE_NUMBER_ID/WABA_ID empty and nothing in the row
	// explains why; whoever reads it goes looking for missing
	// configuration where nothing is missing.
	fmt.Fprintf(tab, "SLUG\tSTATE\tTYPE\tNUMBER\tPHONE_NUMBER_ID\tWABA_ID\tTIMEOUT\tREGISTERED? (nothing is decrypted, no value is shown)\n")
	for _, r := range list {
		fmt.Fprintf(tab, "%s\t%s\t%s\t%s\t%s\t%s\t%dms\t%s\n",
			r.Slug, stateOf(r), r.Type, r.DisplayNumber, r.PhoneNumberID, r.WabaID, r.TimeoutMs,
			strings.Join(presence(r), " "))
	}
	return tab.Flush()
}

func showInstance(args []string, out io.Writer, env environment) error {
	fs := flag.NewFlagSet("instance show", flag.ContinueOnError)
	fs.SetOutput(out)
	slug := fs.String("slug", "", "instance to show")
	if keepGoing, err := parseFlags(fs, args); err != nil || !keepGoing {
		return err
	}

	who := strings.TrimSpace(*slug)
	if who == "" {
		return errors.New("zapgw: --slug is required (use `zapgw instance list` to see the slugs)")
	}

	store, err := openStore(env)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	r, err := store.SummarizeInstance(who)
	if err != nil {
		return fmt.Errorf("zapgw: show instance %q: %w", who, err)
	}

	// T-103: on WhatsApp the three fields below (numero_exibido/phone_number_id/
	// waba_id) are the real identifiers; on Instagram they NEVER exist
	// (ValidateInstanceType rejects registration if they arrive
	// filled in, see internal/config/store.go) — showing them empty
	// next to filled-in fields sends whoever operates it looking for
	// missing configuration where nothing is missing, the same disease
	// T-099 already fixed in GET /v1/estado. Marked with
	// outbound.NotApplicable (the SAME vocabulary), not omitted: omitting
	// them would change the table's SHAPE depending on the type, and
	// whoever greps a row by name (`grep waba_id`) would stop finding it
	// in half the instances.
	displayedNumber, phoneNumberID, wabaID := r.DisplayNumber, r.PhoneNumberID, r.WabaID
	if r.Type == config.TypeInstagram {
		displayedNumber, phoneNumberID, wabaID = outbound.NotApplicable, outbound.NotApplicable, outbound.NotApplicable
	}

	lines := [][2]string{
		{"slug", r.Slug},
		{"state", stateOf(r)},
		{"type", r.Type},
		{"numero_exibido", displayedNumber},
		{"phone_number_id", phoneNumberID},
		{"waba_id", wabaID},
	}
	if r.Type == config.TypeInstagram {
		// ig_id is an IDENTIFIER, not a secret (the same class as
		// waba_id and phone_number_id) — prints the VALUE. Until this
		// task there was no screen at all that confirmed the value
		// recorded by `instancia rotacionar --ig-id` (T-102): fixing the
		// field with no way to check the fix took.
		lines = append(lines, [2]string{"ig_id", r.IgID})
	}
	lines = append(lines,
		[2]string{"timeout_ms", fmt.Sprintf("%d", r.TimeoutMs)},
		[2]string{"janela_de_cadastro", windowAsText(r, time.Now())},
	)

	tab := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, line := range lines {
		fmt.Fprintf(tab, "%s:\t%s\n", line[0], line[1])
	}
	if err := tab.Flush(); err != nil {
		return err
	}

	fmt.Fprintf(out, "encrypted fields — registered? (nothing is decrypted, and no value is shown):\n")
	fields := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	pairs := presence(r)
	for n, c := range r.Encrypted {
		// With no note, the row ends at the pair: a "\t%s" with an empty
		// note would leave trailing space on almost every row, and
		// invisible trailing space gets in the way of whoever copies the
		// output or compares it with yesterday's.
		if text, has := absenceNote[c.Name]; has && !c.Registered {
			fmt.Fprintf(fields, "  %s\t— %s\n", pairs[n], text)
			continue
		}
		fmt.Fprintf(fields, "  %s\n", pairs[n])
	}
	return fields.Flush()
}

// rotateInstance swaps the secrets of an instance that ALREADY
// EXISTS.
//
// WHY IT EXISTS: until T-017, an existing instance's `app_secret`,
// `verify_token`, `token_envio`, `segredo_entrega` and `callback_url` had
// no write path at all — and spec §7.3 described the app_secret's
// rotation as if it were executable. A doc promising a nonexistent
// mechanism is an error this project has already paid for.
//
// SECRETS COME THROUGH THE ENVIRONMENT, through the SAME variables as
// provisioning (a flag shows up in `ps` and in the shell history).
// Whatever doesn't arrive stays INTACT: PARTIAL rotation — swapping only
// the app_secret — is the normal case, and silently zeroing the rest
// would wipe out the token_envio of an instance that is sending right
// now.
//
// AND NOTHING IS RANDOMLY GENERATED HERE. In provisioning, generating a
// missing secret is a convenience; in rotation it would mean swapping a
// secret in use for a value no one knows.
func rotateInstance(args []string, out io.Writer, env environment) error {
	fs := flag.NewFlagSet("instance rotate", flag.ContinueOnError)
	fs.SetOutput(out)
	// There is NO rename flag, and the absence is the guarantee: the
	// slug becomes /v1/inbound/{slug} and is already pasted into Meta's
	// panel. It says WHICH instance to swap, never what to swap it into.
	slug := fs.String("slug", "", "instance whose secrets will be swapped. The slug is IMMUTABLE: it says WHICH instance, it never becomes a new value")
	callbackURL := fs.String("callback-url", "", "new callback_url; https:// required. Only swapped if the flag IS PASSED; pass empty to clear it (send-only instance)")
	// T-102: ig_id is an IDENTIFIER, not a secret (the same class as
	// waba_id and phone_number_id) — that is why it is a FLAG, like in
	// `provisionar instancia`, and not an environment variable. Only
	// applies to a --tipo instagram instance: the write is rejected with
	// an error on a whatsapp instance (see the validation right below,
	// which REUSES config.ValidateInstanceType).
	igID := fs.String("ig-id", "", "new ig_id (Instagram-scoped Business Account ID) of the instance; an identifier, not a secret. Only applies to a --tipo instagram instance — refused with an error on a whatsapp instance")
	// T-274: the phone number's identifiers — IDENTIFIERS, not secrets, so
	// flags (same class as --ig-id). Whatsapp instances only; swapping
	// --phone-number-id or --waba-id requires the instance to be PAUSED.
	phoneNumberID := fs.String("phone-number-id", "", "new phone_number_id (the consumer changed SIM). whatsapp instances only; the instance must be PAUSED first (`zapgw instance pause`)")
	wabaID := fs.String("waba-id", "", "new waba_id. whatsapp instances only; the instance must be PAUSED first (`zapgw instance pause`)")
	displayNumber := fs.String("numero-exibido", "", "new display number, e.g. \"+55 11 99999-0000\". whatsapp instances only; a label, so it does not require a pause")
	if keepGoing, err := parseFlags(fs, args); err != nil || !keepGoing {
		return err
	}

	who := strings.TrimSpace(*slug)
	if who == "" {
		return errors.New("zapgw: --slug is required")
	}

	// The SAME order and the SAME variables as provisioning: two name
	// lists would diverge, and the symptom would be a secret that
	// "doesn't swap" with nothing flagging it.
	//
	// T-244: `variable` stays the name PRINTED to the operator (unchanged,
	// so an already-familiar "swapped: …" line does not start reading
	// differently) — `newVar` is only the extra name this READS from, empty
	// when the variable is already English (ZAPGW_APP_SECRET,
	// ZAPGW_VERIFY_TOKEN) and has nothing to alias. When `newVar` is set,
	// `variable` is the OLD (Portuguese) name, which is no longer read: if
	// it is SET, the whole command refuses (config.EnvRefusingOld).
	var r config.Rotation
	secrets := []struct {
		variable    string
		newVar      string
		destination **string
	}{
		{"ZAPGW_APP_SECRET", "", &r.AppSecret},
		{"ZAPGW_VERIFY_TOKEN", "", &r.VerifyToken},
		{envSendTokenOld, envSendTokenNew, &r.SendToken},
		{envDeliverySecretOld, envDeliverySecretNew, &r.DeliverySecret},
	}
	var swapped []string
	for _, s := range secrets {
		var value string
		if s.newVar != "" {
			v, err := config.EnvRefusingOld(env, s.newVar, s.variable)
			if err != nil {
				return err
			}
			value = v
		} else {
			value = env(s.variable)
		}
		value = strings.TrimSpace(value)
		if value == "" {
			continue // DO NOT TOUCH
		}
		*s.destination = &value
		printedName := s.variable
		if s.newVar != "" {
			printedName = s.newVar
		}
		swapped = append(swapped, printedName)
	}

	// The TYPED flag is what distinguishes "clear the callback" from
	// "leave it alone": --callback-url's default value is empty, and
	// treating that as a swap request would make every app_secret
	// rotation silently wipe out delivery. fs.Visit only sees the flags
	// that appeared on the command line.
	fs.Visit(func(f *flag.Flag) {
		if f.Name != "callback-url" {
			return
		}
		newOne := strings.TrimSpace(*callbackURL)
		r.CallbackURL = &newOne
		swapped = append(swapped, "--callback-url")
	})

	// ig_id has NO legitimate value to "clear" (unlike callback_url,
	// which can become an outbound-only instance): an instagram instance
	// with no ig_id is impossible to route, and a whatsapp instance
	// should never receive the flag. That is why the criterion is the
	// SAME as the four secrets above — a non-empty value after TrimSpace
	// — and not callback_url's fs.Visit.
	if value := strings.TrimSpace(*igID); value != "" {
		r.IgID = &value
		swapped = append(swapped, "--ig-id")
	}

	// Same criterion as --ig-id: non-empty after TrimSpace; none of the
	// three can be "cleared".
	for _, n := range []struct {
		flag  string
		raw   *string
		field **string
	}{
		{"--phone-number-id", phoneNumberID, &r.PhoneNumberID},
		{"--waba-id", wabaID, &r.WabaID},
		{"--numero-exibido", displayNumber, &r.DisplayNumber},
	} {
		if value := strings.TrimSpace(*n.raw); value != "" {
			*n.field = &value
			swapped = append(swapped, n.flag)
		}
	}
	if r.DisplayNumber != nil {
		if err := config.ValidateDisplayNumber(*r.DisplayNumber); err != nil {
			return fmt.Errorf("zapgw: --numero-exibido: %w", err)
		}
	}

	if len(swapped) == 0 {
		return errors.New("zapgw: nothing to swap — set ZAPGW_APP_SECRET, ZAPGW_VERIFY_TOKEN," +
			" " + envSendTokenNew + " or " + envDeliverySecretNew +
			" in the environment, and/or pass --callback-url, --ig-id, --phone-number-id, --waba-id or --numero-exibido." +
			" Rotating nothing and printing success would leave you thinking the real secret is already on the gateway")
	}
	// The SAME function the store calls — not a second rule (two rules
	// diverge; a function called from two places doesn't). Here it only
	// moves the rejection to before opening the database, with the
	// message pointing at the flag.
	if r.CallbackURL != nil {
		if err := config.ValidateCallbackURL(*r.CallbackURL); err != nil {
			return fmt.Errorf("zapgw: --callback-url: %w", err)
		}
	}
	// Validating --ig-id against the instance's TYPE (whatsapp doesn't
	// have this field) CANNOT happen here: it depends on the type
	// ALREADY RECORDED in the database, which this command hasn't opened
	// yet. store.RotateInstance does that check, reusing
	// config.ValidateInstanceType, before writing any column.

	store, err := openStore(env)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	// T-275: the OLD phone_number_id, read before the UPDATE replaces it —
	// afterwards nobody has it at hand. A lookup failure is left to
	// RotateInstance to report.
	oldPhoneNumberID := ""
	if r.PhoneNumberID != nil {
		if before, err := store.FindInstance(who); err == nil {
			oldPhoneNumberID = before.PhoneNumberID
		}
	}

	if err := store.RotateInstance(who, r); err != nil {
		if errors.Is(err, config.ErrInstanceMustBePaused) {
			return fmt.Errorf("zapgw: instance %q is ACTIVE: swapping --phone-number-id or --waba-id needs it paused first"+
				" (the new number is unproven, and `zapgw smoke` is the only way back to active)."+
				" Run `zapgw instance pause --slug %s` and repeat. Nothing was written", who, who)
		}
		return fmt.Errorf("zapgw: rotate instance %q: %w", who, err)
	}

	// SAY WHICH ONES, never the values — neither the new one nor the
	// old one. The old one is still valid at Meta until the swap over
	// there, so printing it leaks a LIVE secret.
	fmt.Fprintf(out, "instance %q: swapped %s (the value is NOT shown).\n",
		who, strings.Join(swapped, ", "))
	fmt.Fprintf(out, "what is not on that list stayed INTACT.\n")
	// THE ORDER IS THE GUARANTEE: reversed, every delivery between the
	// two steps fails verification — no loss (Meta re-queues for 36h),
	// but with an alarm and pointless noise.
	fmt.Fprintf(out, "now update Meta, and only THEN the gateway — never the other way around.\n")
	if r.VerifyToken != nil {
		// The warning spec §7.4 requires ON SCREEN: the verify_token
		// trap is sneaky because it is only used on the verification
		// GET.
		fmt.Fprintf(out, "watch out for verify_token: swapping it here does NOT break any traffic today — it is only used on the verification GET."+
			" The rejection shows up weeks later, the first time someone re-saves the callback URL in Meta's panel with the old value.\n")
	}
	if r.PhoneNumberID != nil || r.WabaID != nil {
		// T-274: the sequence, in the order it has to happen. `deregister`
		// and `register` both read the phone_number_id recorded NOW, so
		// the OLD number had to come off the air BEFORE this swap.
		fmt.Fprintf(out, "phone number swapped; the instance stays PAUSED. Next, in this order:\n")
		fmt.Fprintf(out, "  1. the OLD number should be off the air at Meta (plain `zapgw instance deregister` reads the phone_number_id"+
			" recorded in the database, which is now the NEW one).\n")
		if oldPhoneNumberID != "" && oldPhoneNumberID != *r.PhoneNumberID {
			fmt.Fprintf(out, "     If it was not yet:  zapgw instance deregister --slug %s --phone-number-id %s --confirmo %s\n",
				who, oldPhoneNumberID, oldPhoneNumberID)
		}
		fmt.Fprintf(out, "  2. zapgw instance register --slug %s --pin-arquivo <file>   (registers the NEW number)\n", who)
		fmt.Fprintf(out, "  3. zapgw smoke --slug %s --destino <E.164>   (proves a send and reactivates the instance)\n", who)
		if oldPhoneNumberID != "" && oldPhoneNumberID != *r.PhoneNumberID {
			fmt.Fprintf(out, "  optional: copy the business profile (picture, description...) from the old number onto the new one:\n")
			fmt.Fprintf(out, "     zapgw instance copy-profile --slug %s --from-phone-number-id %s\n", who, oldPhoneNumberID)
		}
		if r.WabaID != nil {
			fmt.Fprintf(out, "  4. waba_id changed: message templates belong to the WABA — the old WABA's templates do NOT exist in the new one; recreate them.\n")
		}
		fmt.Fprintf(out, "no gateway restart is needed: instances are read from the database on every request (only the token-health verdict of the old number may linger until the next watchdog pass).\n")
	}
	return nil
}

// --- T-048: pausing and removing -------------------------------------------------
//
// The two operations that only used to exist as SQL typed by hand into
// the PRODUCTION database. The cost was never typing SQL: it was WHERE
// it was typed — a `DELETE ... WHERE slug = '…'` with the wrong slug, at
// 6pm, deletes a real consumer's instance, and the database holds the
// six encrypted fields no one has memorized. The CLI exists so the risky
// operation has a NAME, CONFIRMATION, and a TEST.
//
// THERE IS NO `instancia ativar`, and the absence is a decision, not an
// oversight. T-048 left `--sem-prova` out because the decision wasn't
// its to make; T-071 made the decision and it was to NOT OPEN the second
// door: `config.ActivateInstance` remains the only path to `ativo = 1`,
// and `zapgw smoke` remains the only one that calls it. A lab instance
// activates through that SAME fumaca, with the Graph API pointed at the
// fake in cmd/fakegraph/ (ZAPGW_GRAPH_BASE) — the requirement of a
// successful send stays whole. The full reasoning is in
// cmd/zapgw/smoke.go and the recipe in docs/IMPLANTACAO.md.

// pauseInstance brings the instance down without deleting anything.
//
// NO CONFIRMATION, on purpose, and the asymmetry with `remover` is the
// information: pausing has an undo (`zapgw smoke` turns it back on),
// removing has none. Asking for confirmation on both would train whoever
// operates it to type "yes" on autopilot, and the confirmation that
// matters would lose its effect.
func pauseInstance(args []string, out io.Writer, env environment) error {
	fs := flag.NewFlagSet("instance pause", flag.ContinueOnError)
	fs.SetOutput(out)
	slug := fs.String("slug", "", "instance to take down")
	if keepGoing, err := parseFlags(fs, args); err != nil || !keepGoing {
		return err
	}

	who := strings.TrimSpace(*slug)
	if who == "" {
		return errors.New("zapgw: --slug is required (use `zapgw instance list` to see the slugs)")
	}

	store, err := openStore(env)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	if err := store.PauseInstance(who); err != nil {
		return fmt.Errorf("zapgw: pause instance %q: %w", who, err)
	}

	fmt.Fprintf(out, "instance %q PAUSED: the webhook responds 503, and so does sending.\n", who)
	// The consequence that decides whether pausing was the right thing
	// to do: 503 is not 200, so Meta RE-QUEUES and re-sends for up to
	// 36h. A short pause loses no event; a long pause does, with no
	// warning.
	fmt.Fprintf(out, "Meta re-queues what arrives (503 is not 200) and retries for up to 36h — after that, it is lost.\n")
	fmt.Fprintf(out, "to turn it back on:  zapgw smoke --slug %s --destino <number in E.164>\n", who)
	return nil
}

// removeInstance deletes the instance and EVERY row that belongs to
// it.
//
// THE CONFIRMATION IS RETYPING THE SLUG, never a `-y`: a `-y` is one
// key, and whoever is on the wrong command hits the same key. Retyping
// the slug forces the person to look at the name of what they are
// deleting — and the flag still has to MATCH `--slug`, otherwise the
// rejection comes before any write.
func removeInstance(args []string, out io.Writer, env environment) error {
	fs := flag.NewFlagSet("instance remove", flag.ContinueOnError)
	fs.SetOutput(out)
	slug := fs.String("slug", "", "instance to delete. IRREVERSIBLE")
	confirm := fs.String("confirmo", "", "type the slug AGAIN to confirm. There is no -y: deleting the wrong instance cannot be undone")
	if keepGoing, err := parseFlags(fs, args); err != nil || !keepGoing {
		return err
	}

	who := strings.TrimSpace(*slug)
	if who == "" {
		return errors.New("zapgw: --slug is required (use `zapgw instance list` to see the slugs)")
	}
	if strings.TrimSpace(*confirm) != who {
		return fmt.Errorf("zapgw: removing instance %q is IRREVERSIBLE — repeat the slug in --confirmo:"+
			"  zapgw instance remove --slug %s --confirmo %s", who, who, who)
	}

	store, err := openStore(env)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	// WHO LOSES ACCESS, read BEFORE deleting: after the commit the link
	// no longer exists and the question goes unanswered. A consumer who
	// loses the link starts receiving 403, and this is the only moment
	// where it's possible to warn them before they find out on their
	// own.
	var orphans []string
	if consumers, err := store.ListConsumers(); err == nil {
		for _, c := range consumers {
			for _, s := range c.Instances {
				if s == who {
					orphans = append(orphans, c.Name)
				}
			}
		}
	}

	deleted, err := store.RemoveInstance(who)
	if err != nil {
		if errors.Is(err, config.ErrInstanceActive) {
			return fmt.Errorf("zapgw: instance %q is ACTIVE and nothing was deleted."+
				" Pause it first (`zapgw instance pause --slug %s`), check nothing broke, and only then remove it —"+
				" pausing can be undone, removing cannot: %w", who, who, err)
		}
		return fmt.Errorf("zapgw: remove instance %q: %w", who, err)
	}

	fmt.Fprintf(out, "instance %q REMOVED (irreversible). Rows deleted, in a single transaction:\n", who)
	tab := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, a := range deleted {
		fmt.Fprintf(tab, "  %s\t%d\n", a.Table, a.Rows)
	}
	if err := tab.Flush(); err != nil {
		return err
	}
	if len(orphans) > 0 {
		fmt.Fprintf(out, "LOST ACCESS to this instance: %s — their calls to it now get 403.\n",
			strings.Join(orphans, ", "))
	}
	// What the gateway CANNOT delete, and therefore has to say: the
	// subscription on Meta's side. As long as it exists, traffic keeps
	// arriving at /v1/inbound/{slug} and the gateway answers 404
	// (internal/inbound/handler.go), with one journal line per batch —
	// and no one reads the journal out of habit.
	fmt.Fprintf(out, "Meta does NOT know about this: while the Callback URL still points at /v1/inbound/%s, it gets a 404 on every delivery.\n", who)
	fmt.Fprintf(out, "remove the subscription in Meta's panel, or repoint the Callback URL.\n")
	return nil
}

// --- T-151: number registration and two-step PIN -------------------------
//
// PROVISIONING ONLY (the owner's decision, 2026-08-20: "provisioning
// only"): the three operations below touch a number that is ALREADY
// LIVE at Meta and are not consumer surface — see the header of
// internal/meta/registration.go for the source and for the warning that the
// PIN operation is ONE-WAY: there is no way to turn off two-step
// verification through the API, only through the WhatsApp Manager.
//
// 🔴 THE PIN IS A SECRET AND DOES NOT COME THROUGH A FLAG. A hard rule
// of this house, with five leaks in its history (see CLAUDE.md, the
// secrets section): a command-line argument is read by any local process
// in `ps` and shows up in every configuration dump. THERE IS NO `--pin`
// HERE, on purpose — see TestNoSubcommandHasAFlagCalledPin in
// provision_test.go, which goes red if that flag is ever created by
// mistake. The value comes in through an environment variable (ZAPGW_PIN,
// read by the SAME `env` the rest of the file already uses) or through a
// file pointed at by `--pin-file`, which carries the PATH, never the
// value — the same decision as `--bundle-ca` in provisionInstance,
// above.

// readPin returns the PIN from `--pin-file` (when the flag came in) or
// from ZAPGW_PIN — in that order, because the flag is what the person
// just typed and an old environment variable should not win over a
// choice made right now.
//
// THE FILE IS READ HERE, and the content is not kept: like the PEM from
// --bundle-ca, the gateway cannot depend on a file continuing to exist
// (and with the same content) after this call.
func readPin(env environment, file string) (string, error) {
	if file != "" {
		raw, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("zapgw: --pin-arquivo: read %s: %w", file, err)
		}
		pin := strings.TrimSpace(string(raw))
		if pin == "" {
			return "", fmt.Errorf("zapgw: --pin-arquivo: %s is empty", file)
		}
		return pin, nil
	}
	pin := strings.TrimSpace(env("ZAPGW_PIN"))
	if pin == "" {
		return "", errors.New("zapgw: the pin is required — set ZAPGW_PIN in the environment or pass --pin-arquivo" +
			" with the PATH to a file containing the pin (NEVER --pin: a command-line argument shows up" +
			" in the `ps` of any local process and in every configuration dump)")
	}
	return pin, nil
}

// instanceForTalkingToMeta opens the store, looks up `who`, and builds
// the Graph API client — the SAME sequence registerInstance,
// deregisterInstance, and changeInstancePin all need before calling
// Meta. Returns the store ALREADY CLOSED: none of the three functions
// write to the database (whoever records TokenSetAt and the rest is
// the owner's rotation, not this command), so there is no reason to hold
// the connection open during the network call.
func instanceForTalkingToMeta(env environment, who string) (config.Instance, *meta.Client, error) {
	store, err := openStore(env)
	if err != nil {
		return config.Instance{}, nil, err
	}
	defer func() { _ = store.Close() }()

	inst, err := store.FindInstance(who)
	if err != nil {
		if errors.Is(err, config.ErrInstanceNotFound) {
			return config.Instance{}, nil, fmt.Errorf("zapgw: instance %q does not exist (use `zapgw instance list` to see the slugs): %w", who, err)
		}
		return config.Instance{}, nil, fmt.Errorf("zapgw: look up instance %q: %w", who, err)
	}
	return inst, meta.NewClient(&http.Client{}, graphBase(env)), nil
}

// registerInstance turns on the number's two-step verification with
// Meta.
//
// The PIN is never printed — not the value, not a prefix, not even the
// length — in the output nor in any error: see the header of
// internal/meta/registration.go, sendRegistration, which guarantees the same on
// the HTTP client side.
func registerInstance(args []string, out io.Writer, env environment) error {
	fs := flag.NewFlagSet("instance register", flag.ContinueOnError)
	fs.SetOutput(out)
	slug := fs.String("slug", "", "instance to register with Meta (turns on two-step verification). REQUIRED")
	pinFile := fs.String("pin-arquivo", "", "file with the 6-digit pin (the PATH, never the value)."+
		" Alternative: environment variable ZAPGW_PIN. There is no --pin")
	if keepGoing, err := parseFlags(fs, args); err != nil || !keepGoing {
		return err
	}

	who := strings.TrimSpace(*slug)
	if who == "" {
		return errors.New("zapgw: --slug is required (use `zapgw instance list` to see the slugs)")
	}
	pin, err := readPin(env, strings.TrimSpace(*pinFile))
	if err != nil {
		return err
	}

	inst, client, err := instanceForTalkingToMeta(env, who)
	if err != nil {
		return err
	}

	if err := client.Register(context.Background(), inst.PhoneNumberID, inst.SendToken, pin); err != nil {
		return fmt.Errorf("zapgw: register %q with Meta: %w", who, err)
	}

	fmt.Fprintf(out, "instance %q REGISTERED with Meta — two-step verification turned on with the pin provided.\n", who)
	fmt.Fprintln(out, "this is ONE-WAY: there is no Cloud API endpoint to TURN OFF two-step")
	fmt.Fprintln(out, "verification — only the WhatsApp Manager, outside this API, can.")
	return nil
}

// deregisterInstance takes the number OFF the air in production, at
// Meta: after it, no message goes in or out through this phone_number_id
// until a new `instancia record`.
//
// THE SAME PATTERN AS `instancia remover`: `--confirmo <slug>`, the slug
// retyped, no `-y` — and the check happens BEFORE opening the store or
// touching the network, so typing the command with no `--confirmo` fails
// fast and with no effect at all.
func deregisterInstance(args []string, out io.Writer, env environment) error {
	fs := flag.NewFlagSet("instance deregister", flag.ContinueOnError)
	fs.SetOutput(out)
	slug := fs.String("slug", "", "instance to take OFF THE AIR at Meta. REQUIRED")
	confirm := fs.String("confirmo", "", "type the slug AGAIN to confirm (with --phone-number-id: the id again). There is no -y")
	otherNumber := fs.String("phone-number-id", "", "take THIS number off the air instead of the one recorded"+
		" (an old number left behind by `instance rotate --phone-number-id`). Optional")
	if keepGoing, err := parseFlags(fs, args); err != nil || !keepGoing {
		return err
	}

	who := strings.TrimSpace(*slug)
	if who == "" {
		return errors.New("zapgw: --slug is required (use `zapgw instance list` to see the slugs)")
	}
	if other := strings.TrimSpace(*otherNumber); other != "" {
		return deregisterOtherNumber(who, other, strings.TrimSpace(*confirm), out, env)
	}
	if strings.TrimSpace(*confirm) != who {
		return fmt.Errorf("zapgw: deregistering %q TAKES THE PRODUCTION NUMBER OFF THE AIR at Meta — no message"+
			" goes in or out through this phone_number_id until a new `zapgw instance register`. Repeat the slug in"+
			" --confirmo:  zapgw instance deregister --slug %s --confirmo %s", who, who, who)
	}

	inst, client, err := instanceForTalkingToMeta(env, who)
	if err != nil {
		return err
	}

	if err := client.Deregister(context.Background(), inst.PhoneNumberID, inst.SendToken); err != nil {
		return fmt.Errorf("zapgw: deregister %q with Meta: %w", who, err)
	}

	fmt.Fprintf(out, "instance %q DEREGISTERED at Meta — the number is OFF THE AIR: no message goes in or out"+
		" through it now.\n", who)
	fmt.Fprintf(out, "this did NOT delete anything here on the gateway: the row is still in the database. To turn it back on, register"+
		" it again with a pin:  zapgw instance register --slug %s\n", who)
	return nil
}

// deregisterOtherNumber is the `--phone-number-id` form (T-276): it takes a
// number that is NOT the instance's recorded one off the air (the old
// number after a swap), with the instance's send token. Confirmation is
// the id retyped, not the slug, and the id equal to the recorded one is
// refused. Every refusal happens before the network; the database and the
// instance's `ativo` are never touched.
func deregisterOtherNumber(who, other, confirm string, out io.Writer, env environment) error {
	if !meta.PhoneNumberIDValid(other) {
		return fmt.Errorf("zapgw: --phone-number-id: %w", meta.ErrInvalidPhoneNumberID)
	}
	if confirm != other {
		return fmt.Errorf("zapgw: deregistering %s TAKES THAT NUMBER OFF THE AIR at Meta — what arrives on it is dropped"+
			" in silence. Because it is not the number recorded on %q, retype the ID (not the slug) in --confirmo:"+
			"  zapgw instance deregister --slug %s --phone-number-id %s --confirmo %s", other, who, who, other, other)
	}
	inst, client, err := instanceForTalkingToMeta(env, who)
	if err != nil {
		return err
	}
	if other == inst.PhoneNumberID {
		return fmt.Errorf("zapgw: %s is the number recorded on %q: use the form without --phone-number-id"+
			" (confirmed with the slug)", other, who)
	}
	if err := client.Deregister(context.Background(), other, inst.SendToken); err != nil {
		// T-277: code 33 WITH "has been deleted" is the desired state, not a
		// failure. Code 33 alone also means "no such object / missing
		// permission" (token without access to that id) and stays an error.
		var me *meta.MetaError
		if errors.As(err, &me) && me.MetaCode == 33 && strings.Contains(strings.ToLower(me.Message), "has been deleted") {
			fmt.Fprintf(out, "Meta reports number %s is already deleted — there is nothing to take off the air.\n", other)
			return nil
		}
		return fmt.Errorf("zapgw: deregister %s with Meta: %w", other, err)
	}
	fmt.Fprintf(out, "number %s DEREGISTERED at Meta — it is OFF THE AIR.\n", other)
	fmt.Fprintf(out, "the number recorded on instance %q was NOT affected, and nothing was changed on the gateway.\n", who)
	return nil
}

// changeInstancePin swaps the two-step verification PIN of an instance
// that is ALREADY REGISTERED. Does NOT turn verification on or off — only
// swaps the key; see `registerInstance` to turn it on the first time,
// and this section's header for why the reverse does NOT EXIST.
func changeInstancePin(args []string, out io.Writer, env environment) error {
	fs := flag.NewFlagSet("instance pin", flag.ContinueOnError)
	fs.SetOutput(out)
	slug := fs.String("slug", "", "instance whose two-step verification pin will be swapped. REQUIRED")
	pinFile := fs.String("pin-arquivo", "", "file with the NEW 6-digit pin (the PATH, never the value)."+
		" Alternative: environment variable ZAPGW_PIN. There is no --pin")
	if keepGoing, err := parseFlags(fs, args); err != nil || !keepGoing {
		return err
	}

	who := strings.TrimSpace(*slug)
	if who == "" {
		return errors.New("zapgw: --slug is required (use `zapgw instance list` to see the slugs)")
	}
	pin, err := readPin(env, strings.TrimSpace(*pinFile))
	if err != nil {
		return err
	}

	inst, client, err := instanceForTalkingToMeta(env, who)
	if err != nil {
		return err
	}

	if err := client.SetPin(context.Background(), inst.PhoneNumberID, inst.SendToken, pin); err != nil {
		return fmt.Errorf("zapgw: swap the pin of %q with Meta: %w", who, err)
	}

	fmt.Fprintf(out, "instance %q: two-step verification pin SWAPPED with Meta (the value is NOT shown).\n", who)
	return nil
}

func provision(args []string, out io.Writer, env environment) error {
	if len(args) == 0 {
		return errors.New("zapgw: provision what? (instancia | consumidor)")
	}
	switch args[0] {
	case "instancia":
		return provisionInstance(args[1:], out, env)
	case "consumidor":
		return provisionConsumer(args[1:], out, env)
	default:
		return fmt.Errorf("zapgw: don't know how to provision %q (I know: instancia, consumidor)", args[0])
	}
}

// creationClock is the instant provisionInstance passes to
// config.CreateInstanceAt — the SAME pattern as
// internal/outbound/state.go (printClock): a package var with
// time.Now as the default, which the test swaps for a fixed instant and
// restores with t.Cleanup.
//
// WHY IT EXISTS (T-100): `dispatch` and `menu` are the SAME entry point
// (menu.go calls dispatch internally), so
// TestMenuDoesEXACTLYWhatTheCommandLineDoes invokes them in SEQUENCE —
// two real calls, each capturing the clock at its own instant. Before
// this variable, CreateInstance called time.Now() internally in each
// one, and a clock tick between the two made `carimbos_desde` (T-092) and
// later `token_definido_em` (T-098) diverge by a second — a struct
// equality test becoming flaky on every NEW timestamp field, not just
// those two.
//
// THE FIX IS NOT ZEROING FIELD BY FIELD (that has already failed twice:
// T-092 zeroed StampsSince, and T-098 reopened the same flaw with
// TokenSetAt in under 24h — it is this project's mother trap, a
// hand-written list on top of the schema). The fix is having the test
// inject ONE fixed clock for BOTH calls: with the same instant, both
// timestamps are born IDENTICAL on both paths, and comparing the ENTIRE
// struct works again with no exception at all — not for today's two
// fields, not for the next timestamp someone adds.
var creationClock = time.Now

// randomSecret returns 32 bytes in hex.
//
// crypto/rand, never math/rand: a predictable app_secret lets anyone
// forge the signature inbound checks.
func randomSecret() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("zapgw: generate random secret: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// parseFlags runs fs.Parse and says whether the command should CONTINUE.
//
// `-h` returns (false, nil): asking for help is not a failure — exiting
// != 0 because of it would make a deploy script abort by mistake —, but
// it also does not authorize the command to run with flags that didn't
// come in.
func parseFlags(fs *flag.FlagSet, args []string) (keepGoing bool, err error) {
	err = fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("zapgw: %s: %w", fs.Name(), err)
	}
	return true, nil
}

// provisionInstance creates the instance. SINCE T-079, `--slug` is the
// ONLY required flag.
//
// WHY (the owner's decision, docs/MODELO-DE-USO.md): `waba_id`,
// `phone_number_id`, the number, and the App's secrets are the
// CONSUMER's data — the owner does not have them, does not keep them,
// and should not broker them. Requiring them here forced a five-value
// conversation with someone he cannot reach. The owner supplies the SLUG
// (which is his because it is immutable and becomes a URL path — "if
// not, users go create abominations"), delivers the minimal package, and
// the consumer registers their own Meta credentials via `POST
// /v1/cadastro`.
//
// THE FLAGS STILL EXIST, and remain the path for a LAB instance
// (docs/IMPLANTACAO.md) and for any instance whose Meta account belongs
// to the owner himself: whoever HAS the values doesn't need a second HTTP
// call to type them in. What changed is that their absence stopped being
// an error.
//
// T-074'S REQUIREMENT DID NOT DISAPPEAR, it moved: `waba_id` and
// `phone_number_id` remain required — at REGISTRATION time
// (config.ValidateMetaRegistration). What T-074 prevented was an ACTIVE and
// incomplete instance; that stays impossible, because only `zapgw smoke`
// activates one and it requires a message that actually went out.
func provisionInstance(args []string, out io.Writer, env environment) error {
	fs := flag.NewFlagSet("provision instancia", flag.ContinueOnError)
	fs.SetOutput(out)
	slug := fs.String("slug", "", "instance identifier; becomes /v1/inbound/{slug}. IMMUTABLE. lowercase, digits and hyphen, 3 to 40. It is the ONLY required flag")
	kind := fs.String("tipo", config.TypeWhatsApp, "\"whatsapp\" (default) or \"instagram\" (T-097). An Instagram instance does NOT use --waba-id/--phone-number-id/--numero-exibido — it uses --ig-id, and requires it AT CREATION TIME: this slice has no API registration for Instagram")
	igID := fs.String("ig-id", "", "Instagram-scoped Business Account ID (an identifier, not a secret). REQUIRED when --tipo=instagram; does not apply to --tipo=whatsapp")
	wabaID := fs.String("waba-id", "", "WABA ID of the account at Meta (an identifier, not a secret). Only with --tipo=whatsapp. OPTIONAL: if the Meta account belongs to the CONSUMER, leave it empty — they register it via POST /v1/cadastro")
	phoneNumberID := fs.String("phone-number-id", "", "Phone Number ID of the number at Meta (an identifier, not a secret). Only with --tipo=whatsapp. OPTIONAL, for the same reason as --waba-id")
	displayedNumber := fs.String("numero-exibido", "", "the number as it shows up to the customer. Only with --tipo=whatsapp. OPTIONAL, for the same reason as --waba-id")
	timeoutMs := fs.Int("timeout-ms", 5000, "deadline of each Graph API call, in ms")
	callbackURL := fs.String("callback-url", "", "where the gateway delivers what Meta sends; https:// required, empty = send-only instance")
	caBundle := fs.String("bundle-ca", "", "PEM file with the consumer's CA, when they don't use a public CA; empty = system CA store. Does NOT turn off verification: it swaps the trust anchor, only for this instance")
	if keepGoing, err := parseFlags(fs, args); err != nil || !keepGoing {
		return err
	}

	// The PATH comes through a flag, the CONTENT does not: an entire
	// PEM in a flag would show up in `ps` and in the shell history. And
	// the file is read HERE, and not kept as a path, because the gateway
	// cannot depend on a file continuing to exist (and with the same
	// content) months later, on the right machine.
	var caPEM string
	if path := strings.TrimSpace(*caBundle); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("zapgw: --bundle-ca: read %s: %w", path, err)
		}
		caPEM = string(raw)
		// An EMPTY file does not become "no bundle": whoever passed the
		// flag meant to register an anchor, and silently falling back to
		// the system store would deliver exactly to the consumer the
		// custom CA exists to cover — with the failure only showing up
		// on the first delivery. A truncated copy is the common way this
		// happens.
		if caPEM == "" {
			return fmt.Errorf("zapgw: --bundle-ca: %s is empty; to use the system's CA store, OMIT the flag: %w",
				path, config.ErrInvalidCABundle)
		}
	}

	inst := config.Instance{
		Slug:          strings.TrimSpace(*slug),
		Type:          strings.TrimSpace(*kind),
		IgID:          strings.TrimSpace(*igID),
		WabaID:        strings.TrimSpace(*wabaID),
		PhoneNumberID: strings.TrimSpace(*phoneNumberID),
		DisplayNumber: strings.TrimSpace(*displayedNumber),
		CallbackURL:   strings.TrimSpace(*callbackURL),
		CABundle:      caPEM,
		TimeoutMs:     *timeoutMs,
	}
	// Trims BEFORE deciding: presence is not content, and a --slug of
	// only spaces would become a /v1/inbound/  route that Meta would
	// never hit correctly.
	//
	// A LIST OF ONE, and it remains a list on purpose: the other three
	// flags left this list in T-079 because their values belong to the
	// CONSUMER (see the header), not because they stopped being
	// necessary. They started being required at registration time
	// instead.
	mandatory := []struct {
		flag  string
		value string
	}{
		{"--slug", inst.Slug},
	}
	for _, o := range mandatory {
		if o.value == "" {
			return fmt.Errorf("zapgw: %s is required", o.flag)
		}
	}
	// BOTH OR NEITHER. Half identification is the one state that serves
	// no purpose: with waba_id and no phone_number_id the instance does
	// not send, and with phone_number_id and no waba_id it rejects every
	// account webhook with an ALARM. Whoever typed one of the two has
	// both on screen — and having neither is the normal case, where the
	// consumer registers both at once (or the instance is Instagram,
	// which never uses either — see ValidateInstanceType right below).
	if (inst.WabaID == "") != (inst.PhoneNumberID == "") {
		return errors.New("zapgw: --waba-id and --phone-number-id go TOGETHER: pass both, or neither" +
			" (neither = the Meta account belongs to the consumer, and they register it via POST /v1/cadastro)")
	}
	if inst.TimeoutMs <= 0 {
		return errors.New("zapgw: --timeout-ms has to be greater than zero")
	}
	// THE SAME functions CreateInstance calls — not a second rule (two
	// rules diverge; a function called from two places doesn't). Calling
	// them here only moves the rejection to BEFORE generating a secret
	// and opening the database, and leaves the message pointing at the
	// flag the person typed.
	if err := config.ValidateSlug(inst.Slug); err != nil {
		return fmt.Errorf("zapgw: --slug: %w", err)
	}
	if err := config.ValidateCallbackURL(inst.CallbackURL); err != nil {
		return fmt.Errorf("zapgw: --callback-url: %w", err)
	}
	if err := config.ValidateCABundle(inst.CABundle); err != nil {
		return fmt.Errorf("zapgw: --bundle-ca: %w", err)
	}
	// T-097: the SAME function CreateInstance calls to normalize/check
	// the type — moves the rejection of an Instagram instance with
	// --waba-id (or with no --ig-id) to BEFORE generating a secret and
	// opening the database.
	normalizedType, err := config.ValidateInstanceType(
		inst.Type, inst.WabaID, inst.PhoneNumberID, inst.DisplayNumber, inst.IgID)
	if err != nil {
		return fmt.Errorf("zapgw: --tipo/--ig-id: %w", err)
	}
	inst.Type = normalizedType

	// T-114, item 2: --tipo instagram with NO ZAPGW_APP_SECRET or NO
	// ZAPGW_TOKEN_ENVIO in the environment is REJECTED here — before
	// generating a secret and before opening the database. Instagram
	// NEVER falls into the `consumerMeta` branch (below: this slice
	// has no equivalent POST /v1/cadastro for Instagram, T-111 declared
	// it WhatsAppOnly), so without this rejection both secrets were
	// RANDOMLY GENERATED and the command finished successfully —
	// README.md:118-120 says creation "requires" both variables, and
	// until now that was false. The randomly generated app_secret is
	// especially serious: it rejects EVERY webhook by HMAC (the signature
	// Meta sends uses the REAL app_secret, which the generated one never
	// matches), and nothing in the command warned about it — the operator
	// only found out at the smoke test or on the first webhook, hours
	// later.
	if inst.Type == config.TypeInstagram {
		var missing []string
		if strings.TrimSpace(env("ZAPGW_APP_SECRET")) == "" {
			missing = append(missing, "ZAPGW_APP_SECRET")
		}
		// T-244: envSendTokenOld (ZAPGW_TOKEN_ENVIO) is no longer read —
		// if it is set, the whole command refuses (config.EnvRefusingOld),
		// naming envSendTokenNew.
		sendToken, err := config.EnvRefusingOld(env, envSendTokenNew, envSendTokenOld)
		if err != nil {
			return err
		}
		if strings.TrimSpace(sendToken) == "" {
			missing = append(missing, envSendTokenNew)
		}
		if len(missing) > 0 {
			return fmt.Errorf("zapgw: --tipo instagram requires %s in the environment — this slice has no "+
				"equivalent POST /v1/cadastro for Instagram (T-111), so a value randomly generated here "+
				"would never be replaced with a real one: the instance would be born and never work (a "+
				"randomly generated app_secret silently rejects every webhook by HMAC)",
				strings.Join(missing, " and "))
		}
	}

	// This list's order matches the documented variables; each one
	// points at the field it fills, so "where does this secret come
	// from?" has a single answer.
	//
	// THE META ACCOUNT BELONGS TO THE CONSUMER when the instance is
	// WhatsApp and it brought no identification at all — and that is the
	// same question that decides the delivery package, further below.
	// INSTAGRAM NEVER FALLS HERE: this slice has no equivalent
	// RegisterMeta for Instagram (it is not in T-097's Files), so
	// `app_secret`/`token_envio` for an Instagram instance HAS to come
	// FROM THIS CALL — via env, and now (T-114) ONLY via env: the check
	// right above REJECTS creation if either one is missing, so the
	// generation below never runs for Instagram (it gets there with both
	// already guaranteed present). Before this check, `inst.WabaID == ""`
	// (always true for an Instagram instance, which NEVER has a waba_id —
	// see ValidateInstanceType) made an Instagram instance fall into
	// the "toRegister" branch and be born with app_secret/token_envio
	// LITERALLY EMPTY, with no generation at all. 🔴 The sentence that
	// used to be here — "impossible to fix without SQL by hand" — was
	// FALSE (T-114): `zapgw instance rotate --slug <slug>` swaps
	// either one without touching SQL. The real problem was never
	// "impossible to fix": it was the instance being born BROKEN and the
	// command finishing successfully with no warning — that is what the
	// check above closes, at the source.
	consumerMeta := inst.Type != config.TypeInstagram && inst.WabaID == ""

	secrets := []struct {
		variable string
		// newVar is variable's English pair (T-214) — empty when variable
		// is already English (ZAPGW_APP_SECRET, ZAPGW_VERIFY_TOKEN) and has
		// nothing to alias. `variable` stays what is PRINTED below
		// (generated/swapped messages, unchanged), `newVar` only widens
		// what this READS from.
		newVar      string
		field       string
		destination *string
		// shared flags the secret whose value has to reach
		// someone OUTSIDE this gateway for provisioning to FINISH. See
		// the T-052 block below: it is the difference that decides
		// whether generating it silently is a convenience or a
		// stillborn instance.
		shared bool
		// fromConsumerMeta flags the secret that is NOT OURS: it
		// exists in someone else's Meta account and the gateway only
		// stores it. See the T-079 block right below.
		fromConsumerMeta bool
	}{
		{"ZAPGW_APP_SECRET", "", "app_secret", &inst.AppSecret, false, true},
		{"ZAPGW_VERIFY_TOKEN", "", "verify_token", &inst.VerifyToken, true, false},
		{envSendTokenOld, envSendTokenNew, "token_envio", &inst.SendToken, false, true},
		{envDeliverySecretOld, envDeliverySecretNew, "segredo_entrega", &inst.DeliverySecret, true, false},
	}
	var generated []string
	var toRegister []string
	var drawnShared [][2]string
	for _, s := range secrets {
		var raw string
		if s.newVar != "" {
			// T-244: s.variable (the OLD name) is no longer read — if it
			// is set, the whole command refuses (config.EnvRefusingOld).
			v, err := config.EnvRefusingOld(env, s.newVar, s.variable)
			if err != nil {
				return err
			}
			raw = v
		} else {
			raw = env(s.variable)
		}
		if value := strings.TrimSpace(raw); value != "" {
			*s.destination = value
			continue
		}
		// --- T-079: DO NOT GENERATE A SECRET THAT BELONGS TO SOMEONE ELSE ---------------
		//
		// Generating every missing secret was correct as long as
		// `app_secret` and `token_envio` could be ANY value — they only
		// existed inside the gateway, and a generated value no one used
		// was harmless (the rule and the whole reasoning are in
		// `printSharedSecrets`, T-052).
		//
		// WITH THE CONSUMER'S META ACCOUNT THAT STOPPED BEING TRUE, and
		// the damage lands on the ONLY read surface that exists:
		// `instancia mostrar` and the registration's response only say
		// `cadastrado: sim|nao` (nothing is decrypted, since T-020). A
		// generated value makes both say `app_secret=sim` about a secret
		// the consumer's Meta account never saw — meaning the gateway
		// starts CLAIMING it is configured when it isn't, and the one
		// question the owner and the consumer can ask loses its answer.
		// Leaving it EMPTY is what keeps `sim` meaning "they registered
		// it".
		//
		// And the risk of being born "with no secret" does not exist:
		// the instance is born PAUSED, `zapgw smoke` is the only path to
		// activate it, and it requires a message that actually went out
		// — impossible without a real token_envio.
		if s.fromConsumerMeta && consumerMeta {
			toRegister = append(toRegister, s.field)
			continue
		}
		value, err := randomSecret()
		if err != nil {
			return err
		}
		*s.destination = value
		if s.shared {
			drawnShared = append(drawnShared, [2]string{s.field, value})
			continue
		}
		printedName := s.variable
		if s.newVar != "" {
			printedName = s.newVar
		}
		generated = append(generated, printedName)
	}

	store, err := openStore(env)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	if err := store.CreateInstanceAt(inst, creationClock()); err != nil {
		return fmt.Errorf("zapgw: create instance %q: %w", inst.Slug, err)
	}

	fmt.Fprintf(out, "instance %q created.\n", inst.Slug)
	if len(generated) > 0 {
		// SAY WHICH ONES, never the value: without this line the
		// operator walks away thinking their own app_secret was used
		// when it was actually generated, and inbound would reject
		// Meta's HMAC with no one understanding why.
		fmt.Fprintf(out, "secrets randomly generated here (the value is NOT shown): %s\n",
			strings.Join(generated, ", "))
	}
	if len(toRegister) > 0 {
		// SAY WE DID NOT GENERATE THEM, and why: without this line the
		// owner sees `app_secret=nao` in `instancia mostrar` and treats
		// it as a defect.
		fmt.Fprintf(out, "NOT randomly generated, because they belong to the CONSUMER's Meta account: %s — they register them via POST /v1/cadastro.\n",
			strings.Join(toRegister, ", "))
	}
	printSharedSecrets(out, inst.Slug, drawnShared)
	if inst.CABundle != "" {
		// SAY the anchor changed, and say it loosens nothing: without
		// this line, "I registered the CA" and "I turned off
		// verification" become the same thing in whoever operated it's
		// head.
		fmt.Fprintf(out, "custom CA bundle registered for this instance: certificate verification stays STRICT, only the trust anchor changes.\n")
	}
	webhook, err := webhookURL(env, inst.Slug)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "webhook to paste into Meta: %s\n", webhook)
	fmt.Fprintf(out, "the instance was born PAUSED: while ativo = 0, the webhook responds 503, and so does sending.\n")
	if inst.Type == config.TypeInstagram {
		fmt.Fprintf(out, "only the smoke test activates it:  zapgw smoke --slug %s --destino <IGSID that sent you a message in the last 24h>\n", inst.Slug)
	} else {
		fmt.Fprintf(out, "only the smoke test activates it:  zapgw smoke --slug %s --destino <number in E.164>\n", inst.Slug)
	}
	// THE DELIVERY PACKAGE only applies to the THIRD-PARTY model with
	// their own Meta account (T-079, docs/MODELO-DE-USO.md) — which is a
	// WhatsApp-ONLY model in this slice (Instagram has no equivalent
	// POST /v1/cadastro). Without this `&&`, an Instagram instance
	// (which is also born with WabaID = "", by definition —
	// ValidateInstanceType) would print a package pointing at a
	// registration route it will never be able to use.
	if inst.Type != config.TypeInstagram && inst.WabaID == "" {
		if err := printDeliveryPackage(out, env, inst.Slug); err != nil {
			return err
		}
	}
	return nil
}

// printDeliveryPackage lists what the owner delivers to the
// consumer — and nothing beyond that (T-079).
//
// WHY IT EXISTS, and why it is a LIST and not a sentence: the
// conversation with a third party happens ONCE, and the owner has no
// channel for "oh, I forgot to send you X". One item forgotten here turns
// into a stuck consumer with no one to ask — and this project's doctrine
// is that, with no channel, the documentation and the message ARE the
// support.
//
// ONLY SHOWS UP WHEN THE INSTANCE IS BORN WITH NO IDENTIFICATION, which
// is the case for a third party with their own Meta account. Whoever
// passed `--waba-id` is creating an instance from THEIR OWN account (a
// lab, or their own business) and is not going to deliver any package to
// anyone.
//
// THE CONSUMER TOKEN IS NOT PRINTED HERE, and the absence is honest: it
// is born in a different command (`zapgw provision consumidor`), which
// requires the instance to already exist. Printing a placeholder in its
// place would be worse than pointing at the command — the owner would
// copy the entire list thinking it is complete.
func printDeliveryPackage(out io.Writer, env environment, slug string) error {
	enrollment, err := enrollmentURL(env)
	if err != nil {
		return err
	}
	webhook, err := webhookURL(env, slug)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "\nDELIVERY PACKAGE — what the CONSUMER needs to receive, and nothing beyond this:\n")
	fmt.Fprintf(out, "  1. the slug:                   %s\n", slug)
	fmt.Fprintf(out, "  2. the registration URL (POST): %s\n", enrollment)
	fmt.Fprintf(out, "  3. the webhook URL, which THEY paste into THEIR Meta panel:\n")
	fmt.Fprintf(out, "                                 %s\n", webhook)
	fmt.Fprintf(out, "  4. the verify_token and segredo_entrega printed above\n")
	fmt.Fprintf(out, "  5. the consumer token, which comes out of the next command:\n")
	fmt.Fprintf(out, "     zapgw provision consumidor --nome <their-name> --instancias %s\n", slug)
	fmt.Fprintf(out, "THEY are the one who registers waba_id, phone_number_id, number, app_secret, token_envio and callback_url,\n")
	fmt.Fprintf(out, "via POST /v1/cadastro — you do not need these values and should not ask for them.\n")
	// THE WINDOW, told to the owner at creation time, because he is the
	// one who has the command to reopen it and he is the one who will
	// receive the request when it closes.
	fmt.Fprintf(out, "they have %s to register, counted from THEIR FIRST insertion (not from now).\n",
		config.RegistrationWindow)
	fmt.Fprintf(out, "if they get stuck after that:  zapgw instance reopen-enrollment --slug %s --confirmo %s\n", slug, slug)
	return nil
}

// enrollmentURL assembles the POST /v1/cadastro URL from its OWN variable,
// ZAPGW_ENROLLMENT_URL, and never from ZAPGW_PUBLIC_URL. With the same
// honesty as webhookURL: without it, it prints a VISIBLE placeholder,
// never a guessed host or port.
//
// WHY A VARIABLE OF ITS OWN: THIS URL IS ON THE LAN (docs/IMPLANTACAO.md:
// the internal port matches by EXCLUDING /v1/inbound), while the public
// host only serves /v1/inbound. Building it from ZAPGW_PUBLIC_URL printed
// an address that answers 404 (measured 2026-11-10 and 2026-11-12), and a
// consumer copying the package literally registered in the wrong place.
// The value is the internal base, scheme and port included (for example
// https://gateway.example:8443). Whether a real third party should reach
// it from the internet is an owner decision still OPEN
// (docs/MODELO-DE-USO.md): until then, whoever registers is whoever has
// access to the gateway's network.
func enrollmentURL(env environment) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(env(envEnrollmentURL)), "/")
	if base == "" {
		base = "https://<set " + envEnrollmentURL + ">"
	}
	return base + "/v1/cadastro", nil
}

// reopenEnrollment gives the consumer back the right to write their own
// configuration — and ONLY that.
//
// THE CONFIRMATION IS RETYPING THE SLUG, like in `instancia remover`,
// and the reason here is different from there: reopening deletes
// nothing, but reopening the WRONG slug means silently giving one
// consumer 24h of write access to another's instance — nothing fails,
// nothing flags it, and the owner walks away thinking he unblocked the
// consumer who complained (who is still stuck).
func reopenEnrollment(args []string, out io.Writer, env environment) error {
	fs := flag.NewFlagSet("instance reopen-enrollment", flag.ContinueOnError)
	fs.SetOutput(out)
	slug := fs.String("slug", "", "instance whose registration window will be reopened")
	confirm := fs.String("confirmo", "", "type the slug AGAIN to confirm. Reopening the wrong slug gives that consumer 24h of write access to another instance, with nothing flagging it")
	if keepGoing, err := parseFlags(fs, args); err != nil || !keepGoing {
		return err
	}

	who := strings.TrimSpace(*slug)
	if who == "" {
		return errors.New("zapgw: --slug is required (use `zapgw instance list` to see the slugs)")
	}
	if strings.TrimSpace(*confirm) != who {
		return fmt.Errorf("zapgw: reopening %q's window gives its consumer 24h of write access — repeat the slug in --confirmo:"+
			"  zapgw instance reopen-enrollment --slug %s --confirmo %s", who, who, who)
	}

	store, err := openStore(env)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	if err := store.ReopenRegistrationWindow(who); err != nil {
		return fmt.Errorf("zapgw: reopen the registration window of instance %q: %w", who, err)
	}

	fmt.Fprintf(out, "instance %q: registration window REOPENED.\n", who)
	// WHAT CHANGED AND WHAT DIDN'T, in this order: the expensive
	// confusion here would be the owner thinking he fixed the consumer's
	// configuration.
	fmt.Fprintf(out, "no configuration field was touched — the CONSUMER is still the one who registers, via POST /v1/cadastro.\n")
	fmt.Fprintf(out, "the clock does NOT start now: the %s count from the next time they register something.\n",
		config.RegistrationWindow)
	fmt.Fprintf(out, "let them know — the gateway has no way to notify anyone.\n")
	return nil
}

// printSharedSecrets shows, ONCE, the generated secrets that
// someone OUTSIDE this gateway needs to type somewhere else.
//
// --- T-052: why these TWO are shown and the other two aren't ------------
//
// The CLI generates every missing secret and says WHICH ones it
// generated, never the value. For `app_secret` and `token_envio` that is
// correct and remains so: the real value is chosen by Meta and registered
// here; no one needs to read back what the gateway generated (and if the
// generated one ever gets used, inbound rejects the HMAC and the error
// shows up).
//
// The other two are SHARED by definition — provisioning only FINISHES
// when their value reaches a person:
//   - `verify_token`   — the owner types it into Meta's panel;
//   - `segredo_entrega`— the consumer puts it in their `.env` to check
//     the delivery's signature.
//
// Generated and never shown, both would stay ILLEGIBLE FOREVER (the
// store keeps them encrypted and nothing is ever decrypted back in any
// command): the instance is born, `instancia mostrar` says
// `verify_token=sim segredo_entrega=sim` — looks complete — and it is
// IMPOSSIBLE to finish provisioning, with no error pointing at the cause.
// The symptom shows up days later, in Meta's panel, as "verification is
// rejecting", which sends you looking in the wrong place. It cost an
// extra rotation in T-046 (2026-07-28).
//
// THE TASK HAD TWO WAYS OUT — reject creation without them, or generate
// and print only these two. THIS IMPLEMENTATION PRINTS, and why:
//
//  1. a secret whose job is to be CARRIED by a person is going to be
//     seen by a person. Refusing to show it does not reduce human
//     exposure — it only moves the value's GENERATION outside, where it
//     is worse;
//  2. and it is worse in a measurable way: a human in a hurry makes up
//     `segredo123`. `segredo_entrega` is the HMAC key for EVERY delivery
//     to the consumer; it is exactly the value that cannot depend on
//     inspiration. Here it comes from crypto/rand, 32 bytes
//     (`randomSecret`);
//  3. refusing would have a legitimate false positive: an OUTBOUND-ONLY
//     instance (`callback_url` empty — a normal state, see
//     `absenceNote`) never uses `segredo_entrega`, and requiring it
//     would block a case this project deliberately supports;
//  4. it invents no new mechanism: it is the SAME warning and the SAME
//     format as the consumer token (`printConsumerToken`), which
//     already existed.
//
// THE ACCEPTED COST, written down because it is real: the value passes
// through the terminal, and a terminal becomes a transcript — that is how
// four secrets leaked on 2026-07-28. It is accepted because (a) it is the
// same cost the consumer token has always paid, (b) the value has to be
// copied one way or another, and (c) a cheap way out exists if it leaks:
// `zapgw instance rotate`. The alternative did not eliminate the
// exposure, it only moved it to a weaker value.
//
// WHOEVER PASSED THE VALUE THROUGH THE ENVIRONMENT sees nothing here:
// they already have the value, and printing it again would be exposing
// it for free.
func printSharedSecrets(out io.Writer, slug string, pairs [][2]string) {
	if len(pairs) == 0 {
		return
	}
	fmt.Fprintf(out, "SAVE the values below NOW — the gateway only keeps them encrypted and will NOT show them again.\n")
	fmt.Fprintf(out, "they were randomly generated here and are SHARED: without them in the hands of whoever configures, provisioning does not finish.\n")
	for _, p := range pairs {
		fmt.Fprintf(out, "%s: %s\n", p[0], p[1])
		switch p[0] {
		case "verify_token":
			fmt.Fprintf(out, "  ^ this is the value you type into Verify Token in Meta's panel.\n")
		case "segredo_entrega":
			fmt.Fprintf(out, "  ^ this is the value the CONSUMER puts in their .env to check the delivery's signature.\n")
		}
	}
	// The way out for whoever closes the terminal before copying.
	// Without this line, the only apparent way out becomes recreating
	// the instance — and the slug is IMMUTABLE, so recreating isn't even
	// possible. `rotacionar` does NOT generate: the new value comes from
	// the environment, so whoever rotates it already knows what it is.
	fmt.Fprintf(out, "lost it? there is no way to recover it — generate a new value and put it in the environment:\n")
	fmt.Fprintf(out, "  ZAPGW_VERIFY_TOKEN=<new> zapgw instance rotate --slug %s\n", slug)
}

// webhookURL assembles the URL to paste into Meta's panel.
//
// The public host is NOT guessed: it comes from ZAPGW_PUBLIC_URL. Without
// it the command prints a VISIBLE placeholder instead of guessing a
// domain — a wrong URL pasted into Meta makes the webhook fail silently on
// both sides, which is exactly the failure mode recorded in
// docs/ARMADILHAS.md. The OLD name (ZAPGW_URL_PUBLICA) is no longer read
// (T-244): setting it REFUSES the command.
func webhookURL(env environment, slug string) (string, error) {
	raw, err := config.EnvRefusingOld(env, envPublicURLNew, envPublicURLOld)
	if err != nil {
		return "", err
	}
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	if base == "" {
		base = "https://<set " + envPublicURLNew + ">"
	}
	return base + "/v1/inbound/" + slug, nil
}

func provisionConsumer(args []string, out io.Writer, env environment) error {
	fs := flag.NewFlagSet("provision consumidor", flag.ContinueOnError)
	fs.SetOutput(out)
	name := fs.String("nome", "", "name of the consumer system")
	list := fs.String("instancias", "", "slugs it may use, comma-separated")
	if keepGoing, err := parseFlags(fs, args); err != nil || !keepGoing {
		return err
	}

	whoIs := strings.TrimSpace(*name)
	if whoIs == "" {
		return errors.New("zapgw: --nome is required")
	}

	var slugs []string
	for _, s := range strings.Split(*list, ",") {
		if s = strings.TrimSpace(s); s != "" {
			slugs = append(slugs, s)
		}
	}
	if len(slugs) == 0 {
		// A consumer with no link at all authenticates and receives 403
		// on everything — a symptom that doesn't look like the cause.
		return errors.New("zapgw: --instancias is required (at least one slug)")
	}

	store, err := openStore(env)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	// CHECK BEFORE CREATING. The foreign_keys PRAGMA would also block
	// the orphan link, but with a database error that doesn't say which
	// slug was wrong; and that is exactly what whoever typed it cares
	// about. Checking here also guarantees nothing is created when the
	// ERROR is in the last slug of the list.
	for _, slug := range slugs {
		if _, err := store.FindInstance(slug); err != nil {
			if errors.Is(err, config.ErrInstanceNotFound) {
				return fmt.Errorf("zapgw: instance %q does not exist — linking to a nonexistent slug turns into a future 403 nobody can explain: %w", slug, err)
			}
			return fmt.Errorf("zapgw: check instance %q: %w", slug, err)
		}
	}

	token, err := randomSecret()
	if err != nil {
		return err
	}
	if err := store.CreateConsumer(whoIs, token, slugs); err != nil {
		return fmt.Errorf("zapgw: create consumer %q: %w", whoIs, err)
	}

	fmt.Fprintf(out, "consumer %q created, with access to: %s\n", whoIs, strings.Join(slugs, ", "))
	printConsumerToken(out, token)
	return nil
}

// printConsumerToken shows the token ONCE, with the warning that
// it does not come back.
//
// IT IS A FUNCTION, and not the same text written in two commands,
// because creation and rotation (T-055) have exactly the same
// consequence — the store only keeps the hash (config.HashToken), so this
// is the only instant the value exists — and two copies of the warning
// diverge the first time someone improves one of them. The "token:
// <value>" format is also a contract with whoever operates it and with
// the tests.
func printConsumerToken(out io.Writer, token string) {
	fmt.Fprintf(out, "SAVE the token below NOW — the gateway only keeps its hash and there is no way to recover it.\n")
	fmt.Fprintf(out, "token: %s\n", token)
}

// rotateConsumer generates a new token for a consumer that
// ALREADY EXISTS and REVOKES the previous one at the same instant.
//
// THERE IS NO FLAG TO KEEP BOTH VALID, and the absence is the guarantee:
// whoever rotates it is reacting to an exposed token, and a rotation
// that leaves the old one working revokes nothing — it only creates the
// feeling of having revoked it. Two tokens coexisting, if ever needed for
// a no-downtime cutover, is a NEW consumer with the same links, deleted
// afterward; not a "--keep".
//
// THE NAME DOES NOT CHANGE and the LINKS DO NOT MOVE (see
// config.RotateConsumer): the name is the primary key and the
// instances it can use live in a different table, which this command
// does not touch.
func rotateConsumer(args []string, out io.Writer, env environment) error {
	fs := flag.NewFlagSet("consumer rotate", flag.ContinueOnError)
	fs.SetOutput(out)
	name := fs.String("nome", "", "consumer whose token will be swapped. The name does not change: it says WHO, never what to swap")
	if keepGoing, err := parseFlags(fs, args); err != nil || !keepGoing {
		return err
	}

	whoIs := strings.TrimSpace(*name)
	if whoIs == "" {
		return errors.New("zapgw: --nome is required (use `zapgw consumer list` to see the names)")
	}

	store, err := openStore(env)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	token, err := randomSecret()
	if err != nil {
		return err
	}
	if err := store.RotateConsumer(whoIs, token); err != nil {
		if errors.Is(err, config.ErrConsumerNotFound) {
			return fmt.Errorf("zapgw: consumer %q does not exist — nothing was rotated, and the token you want to revoke is STILL valid: %w", whoIs, err)
		}
		return fmt.Errorf("zapgw: rotate consumer %q: %w", whoIs, err)
	}

	fmt.Fprintf(out, "consumer %q: token swapped. The PREVIOUS one no longer authenticates — from now on it gets 401.\n", whoIs)
	fmt.Fprintf(out, "the instance links were NOT touched: what it could use before, it still can.\n")
	printConsumerToken(out, token)
	// Without this line, whoever rotated it walks away thinking they're
	// done, and the consumer finds out about the swap through a 401 in
	// production. The gateway has no channel to warn anyone — whoever
	// operates it does.
	fmt.Fprintf(out, "notify the consumer NOW: their calls fail with 401 until they swap the token on their side.\n")
	return nil
}

// listConsumers answers "who has access to this instance?" without
// opening the database by hand — a question that, until T-055, only had
// an answer through SQL.
func listConsumers(args []string, out io.Writer, env environment) error {
	fs := flag.NewFlagSet("consumer list", flag.ContinueOnError)
	fs.SetOutput(out)
	if keepGoing, err := parseFlags(fs, args); err != nil || !keepGoing {
		return err
	}

	store, err := openStore(env)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()

	list, err := store.ListConsumers()
	if err != nil {
		return fmt.Errorf("zapgw: list consumers: %w", err)
	}
	if len(list) == 0 {
		// An empty output cannot be told apart from "the command didn't
		// run" — same reason as `instancia listar`.
		fmt.Fprintf(out, "no consumer registered in this database.\n")
		return nil
	}

	tab := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tab, "NAME\tINSTANCES IT CAN USE (no token, not even the hash, is shown)\n")
	for _, c := range list {
		// A consumer with no link authenticates and receives 403 on
		// EVERYTHING, and a blank row wouldn't say that — the text does,
		// because the symptom doesn't look like the cause.
		which := "(none — it authenticates and gets 403 on everything)"
		if len(c.Instances) > 0 {
			which = strings.Join(c.Instances, ", ")
		}
		fmt.Fprintf(tab, "%s\t%s\n", c.Name, which)
	}
	return tab.Flush()
}
