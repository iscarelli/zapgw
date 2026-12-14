// `zapgw instance copy-profile` (T-275): copies the WhatsApp business
// profile of another phone number onto an instance.
//
// WHY IT EXISTS: after `instance rotate --phone-number-id` (T-274) the new
// number is born with an empty profile (no picture, no description) and the
// old one is no longer read by the gateway. Doing it by hand in Meta's panel
// was the owner's explicit "no".
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/iscarelli/zapgw/internal/config"
	"github.com/iscarelli/zapgw/internal/meta"
	"github.com/iscarelli/zapgw/internal/outbound"
)

// profilePictureClient downloads the origin's picture. nil in production =
// a plain client with STRICT TLS verification (never turned off); tests
// point it at a TLS test server's own client, which trusts only that
// server's certificate.
var profilePictureClient *http.Client

// newPictureClient builds the download client. rt is nil in production (the
// default transport, strict TLS); tests pass a TLS test server's transport.
//
// The picture URL comes from the origin's profile, outside our control, so
// the client has a timeout and refuses a redirect that leaves https or goes
// on for more than 3 hops (T-281).
func newPictureClient(rt http.RoundTripper) *http.Client {
	return &http.Client{
		Transport: rt,
		Timeout:   60 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 3 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "https" {
				return errors.New("redirect to a non-https URL refused")
			}
			return nil
		},
	}
}

// maxProfilePictureBytes caps the download: a profile picture is small, and
// the bytes are held in memory for the upload step.
const maxProfilePictureBytes = 8 << 20

func copyProfile(args []string, out io.Writer, env environment) error {
	fs := flag.NewFlagSet("instance copy-profile", flag.ContinueOnError)
	fs.SetOutput(out)
	slug := fs.String("slug", "", "instance that RECEIVES the profile. REQUIRED")
	from := fs.String("from-phone-number-id", "", "phone_number_id whose business profile is copied (e.g. the OLD number after a swap). REQUIRED")
	if keepGoing, err := parseFlags(fs, args); err != nil || !keepGoing {
		return err
	}

	who := strings.TrimSpace(*slug)
	if who == "" {
		return errors.New("zapgw: --slug is required (use `zapgw instance list` to see the slugs)")
	}
	source := strings.TrimSpace(*from)
	if source == "" {
		return errors.New("zapgw: --from-phone-number-id is required")
	}
	if !meta.PhoneNumberIDValid(source) {
		return fmt.Errorf("zapgw: --from-phone-number-id: %w", meta.ErrInvalidPhoneNumberID)
	}

	inst, client, err := instanceForTalkingToMeta(env, who)
	if err != nil {
		return err
	}
	// Both refusals happen BEFORE any call to Meta.
	if inst.Type == config.TypeInstagram {
		return fmt.Errorf("zapgw: instance %q is an instagram instance: the WhatsApp business profile does not apply", who)
	}
	node := outbound.ProfileNode(inst)
	if source == node {
		return fmt.Errorf("zapgw: --from-phone-number-id is the number already recorded on %q: nothing to copy", who)
	}

	ctx := context.Background()
	profile, err := client.ReadProfile(ctx, source, inst.SendToken)
	if err != nil {
		return fmt.Errorf("zapgw: read the profile of %s: %w", source, err)
	}

	patch, copied, skipped := profilePatchFrom(profile)

	// The picture goes first so ONE write carries texts and handle. Its
	// failure never undoes the texts: they are written either way.
	var pictureErr error
	pictureStatus := "the origin has no picture: not touched"
	if profile.ProfilePictureURL != "" {
		handle, err := uploadProfilePicture(ctx, client, inst.SendToken, profile.ProfilePictureURL)
		if err != nil {
			pictureErr = err
		} else {
			patch.ProfilePictureHandle = &handle
			pictureStatus = "picture copied"
		}
	}

	if len(copied) > 0 || patch.ProfilePictureHandle != nil {
		if err := client.WriteProfile(ctx, node, inst.SendToken, patch); err != nil {
			return fmt.Errorf("zapgw: write the profile on %q: %w", who, err)
		}
	}

	fmt.Fprintf(out, "instance %q: profile of %s copied.\n", who, source)
	fmt.Fprintf(out, "  copied:  %s\n", listOrNone(copied))
	fmt.Fprintf(out, "  skipped (empty at the origin, left untouched): %s\n", listOrNone(skipped))
	if pictureErr != nil {
		fmt.Fprintf(out, "  picture: FAILED — %v\n", pictureErr)
		return fmt.Errorf("zapgw: the texts were written, but the picture was NOT copied (%w)", pictureErr)
	}
	fmt.Fprintf(out, "  picture: %s\n", pictureStatus)
	return nil
}

func listOrNone(names []string) string {
	if len(names) == 0 {
		return "(none)"
	}
	return strings.Join(names, ", ")
}

// profilePatchFrom keeps ONLY the fields that came non-empty: an absent
// field is "don't touch" (nil pointer), never "" — which would erase it.
func profilePatchFrom(p meta.Profile) (patch meta.ProfilePatch, copied, skipped []string) {
	text := func(name, value string, dst **string) {
		if strings.TrimSpace(value) == "" {
			skipped = append(skipped, name)
			return
		}
		v := value
		*dst = &v
		copied = append(copied, name)
	}
	text("about", p.About, &patch.About)
	text("address", p.Address, &patch.Address)
	text("description", p.Description, &patch.Description)
	text("email", p.Email, &patch.Email)
	if len(p.Websites) == 0 {
		skipped = append(skipped, "websites")
	} else {
		w := append([]string(nil), p.Websites...)
		patch.Websites = &w
		copied = append(copied, "websites")
	}
	text("vertical", p.Vertical, &patch.Vertical)
	return patch, copied, skipped
}

// uploadProfilePicture downloads the picture (HTTPS only, bounded) and
// pushes it through the Resumable Upload API — the same three steps as
// `POST /v1/uploads` — returning the handle for profile_picture_handle.
func uploadProfilePicture(ctx context.Context, client *meta.Client, token, pictureURL string) (string, error) {
	parsed, err := url.Parse(pictureURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return "", errors.New("the origin's picture URL is not an https URL")
	}
	hc := profilePictureClient
	if hc == nil {
		hc = newPictureClient(nil)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pictureURL, nil)
	if err != nil {
		return "", errors.New("could not build the picture download request")
	}
	resp, err := hc.Do(req)
	if err != nil {
		// url.Error carries the (signed) URL: keep it out of the output.
		return "", errors.New("picture download failed (transport error)")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("picture download answered HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxProfilePictureBytes+1))
	if err != nil {
		return "", errors.New("picture download interrupted")
	}
	if len(data) == 0 || len(data) > maxProfilePictureBytes {
		return "", errors.New("the picture is empty or larger than the 8 MiB cap")
	}
	mimeType := http.DetectContentType(data)
	ext := ""
	switch mimeType {
	case "image/jpeg":
		ext = ".jpg"
	case "image/png":
		ext = ".png"
	default:
		return "", fmt.Errorf("the picture is %s, not image/jpeg or image/png", mimeType)
	}

	appID, err := client.AppID(ctx, token)
	if err != nil {
		return "", fmt.Errorf("discover the app id: %w", err)
	}
	length := int64(len(data))
	session, err := client.CreateUploadSession(ctx, appID, token, mimeType, "profile"+ext, length)
	if err != nil {
		return "", fmt.Errorf("create the upload session: %w", err)
	}
	handle, err := client.CompleteUpload(ctx, session, token, length, strings.NewReader(string(data)))
	if err != nil {
		return "", fmt.Errorf("upload the picture bytes: %w", err)
	}
	return handle, nil
}
