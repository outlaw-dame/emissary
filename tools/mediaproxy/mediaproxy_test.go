package mediaproxy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

var testNow = time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)

func testSigner(t *testing.T) *Signer {
	t.Helper()
	signer, err := NewSigner([]byte("0123456789abcdef0123456789abcdef"))
	require.NoError(t, err)
	return signer
}

// ---- tokens ----

func TestToken_RoundTrip(t *testing.T) {

	signer := testSigner(t)
	address := "https://remote.example/avatars/a.png?size=large"

	token := signer.Token(address, Avatar, testNow)
	require.NotEmpty(t, token)

	rawURL, purpose, err := signer.Verify(token, testNow)
	require.NoError(t, err)
	require.Equal(t, address, rawURL)
	require.Equal(t, Avatar, purpose)

	require.Equal(t, "https://qwerty.social/.media-proxy/"+token, signer.Address("https://qwerty.social/", address, Avatar, testNow))
}

func TestToken_StableWithinADay(t *testing.T) {

	signer := testSigner(t)
	address := "https://remote.example/a.png"

	// The same picture gets the same address all day, so browsers and CDNs can keep it
	first := signer.Token(address, Avatar, testNow)
	require.NotEmpty(t, first)

	offset := bucketOffset(address, int64(expiryBucket/time.Second))
	start := time.Unix(((testNow.Unix()-offset)/int64(expiryBucket/time.Second))*int64(expiryBucket/time.Second)+offset, 0)
	require.False(t, start.After(testNow))

	require.Equal(t, first, signer.Token(address, Avatar, start))
	require.Equal(t, first, signer.Token(address, Avatar, start.Add(expiryBucket-time.Second)))
	require.NotEqual(t, first, signer.Token(address, Avatar, start.Add(expiryBucket)))
	require.NotEqual(t, first, signer.Token(address, Avatar, start.Add(-time.Second)))
}

func TestToken_LivesBetweenOneAndTwoDays(t *testing.T) {

	signer := testSigner(t)
	address := "https://remote.example/a.png"

	// Whatever moment a token is made at, it works for at least 24 hours and not past 48
	for minute := 0; minute < 3*24*60; minute += 7 {

		issued := testNow.Add(time.Duration(minute) * time.Minute)
		token := signer.Token(address, Avatar, issued)

		_, _, err := signer.Verify(token, issued.Add(24*time.Hour-time.Second))
		require.NoError(t, err, "still good a second short of 24 hours, issued +%d min", minute)

		_, _, err = signer.Verify(token, issued.Add(48*time.Hour))
		require.ErrorIs(t, err, ErrToken, "refused at 48 hours, issued +%d min", minute)
	}
}

func TestToken_ExpiredTokenIsRefused(t *testing.T) {

	signer := testSigner(t)
	token := signer.Token("https://remote.example/a.png", Avatar, testNow)

	_, _, err := signer.Verify(token, testNow.Add(3*24*time.Hour))
	require.ErrorIs(t, err, ErrToken)
}

// Day boundaries are spread out, so a page of pictures does not need all new addresses at the same instant
func TestToken_AddressesRollOverAtDifferentMoments(t *testing.T) {

	signer := testSigner(t)
	rollovers := map[time.Time]bool{}

	for index := range 20 {

		address := fmt.Sprintf("https://remote.example/%d.png", index)
		before := signer.Token(address, Avatar, testNow)

		// Find the first minute in the next day where the token changes
		for minute := 1; minute <= 24*60; minute++ {
			moment := testNow.Add(time.Duration(minute) * time.Minute)
			if signer.Token(address, Avatar, moment) != before {
				rollovers[moment] = true
				break
			}
		}
	}

	require.Greater(t, len(rollovers), 10, "twenty addresses should not share a handful of boundaries")
}

func TestToken_MediaPurposeCannotBeReplayedAsAnother(t *testing.T) {

	signer := testSigner(t)
	address := "https://remote.example/a.gif"
	token := signer.Token(address, Media, testNow)
	require.NotEmpty(t, token)

	_, purpose, err := signer.Verify(token, testNow)
	require.NoError(t, err)
	require.Equal(t, Media, purpose)

	parts := strings.Split(token, ".")
	require.Equal(t, "media", parts[1])

	for _, other := range []string{"avatar", "header", "preview"} {
		parts[1] = other
		_, _, err := signer.Verify(strings.Join(parts, "."), testNow)
		require.ErrorIs(t, err, ErrToken, other)
	}
}

func TestToken_RefusesForgeriesAndOddInput(t *testing.T) {

	signer := testSigner(t)
	other, err := NewSigner([]byte("ffffffffffffffffffffffffffffffff"))
	require.NoError(t, err)

	good := signer.Token("https://remote.example/a.png", Avatar, testNow)
	parts := strings.Split(good, ".")

	swap := func(index int, value string) string {
		changed := append([]string{}, parts...)
		changed[index] = value
		return strings.Join(changed, ".")
	}

	table := map[string]string{
		"another server's key": other.Token("https://remote.example/a.png", Avatar, testNow),
		"changed address":      swap(3, base64.RawURLEncoding.EncodeToString([]byte("https://169.254.169.254/latest/meta-data/"))),
		"changed purpose":      swap(1, "preview"),
		"changed expiry":       swap(2, "zzzzzzzz"),
		"bad signature":        swap(4, "AAAA"),
		"no signature":         strings.Join(parts[:4], "."),
		"extra part":           good + ".x",
		"wrong version":        swap(0, "v2"),
		"empty":                "",
		"too long":             strings.Repeat("a", maxTokenLength+1),
		"unsigned address":     "https://remote.example/a.png",
	}

	for name, token := range table {
		_, _, err := signer.Verify(token, testNow)
		require.ErrorIs(t, err, ErrToken, name)
	}
}

// A token can be well formed and correctly signed and still be too long to parse, so this reaches the length limit
// itself.  Leading zeros on the expiry are legal base 36, which makes a long token out of otherwise good parts.
func TestToken_RefusesAnOverlongTokenThatIsOtherwiseValid(t *testing.T) {

	signer := testSigner(t)
	parts := strings.Split(signer.Token("https://remote.example/a.png", Avatar, testNow), ".")

	build := func(zeros int) string {
		prefix := strings.Join([]string{parts[0], parts[1], strings.Repeat("0", zeros) + parts[2], parts[3]}, ".")
		return prefix + "." + base64.RawURLEncoding.EncodeToString(signer.sign(prefix))
	}

	_, _, err := signer.Verify(build(10), testNow)
	require.NoError(t, err, "padded, but not too long")

	long := build(maxTokenLength)
	require.Greater(t, len(long), maxTokenLength)

	_, _, err = signer.Verify(long, testNow)
	require.ErrorIs(t, err, ErrToken)
}

func TestToken_OnlySignsPublicWebAddresses(t *testing.T) {

	signer := testSigner(t)

	refused := []string{
		"", "ftp://remote.example/a.png", "file:///etc/passwd", "javascript:alert(1)", "data:image/png;base64,AAAA",
		"//remote.example/a.png", "/a.png", "https:///a.png", "https://user:pass@remote.example/a.png",
		"https://remote.example/a.png#frag", "https://remote.example/a b.png", "https://remote.example/a\r\nHost: x",
		"https://remote.example/" + strings.Repeat("a", maxURLLength),
	}

	for _, address := range refused {
		require.False(t, Proxyable(address), address)
		require.Empty(t, signer.Token(address, Avatar, testNow), address)
	}

	require.Empty(t, signer.Token("https://remote.example/a.png", Purpose("other"), testNow))
	require.True(t, Proxyable("http://remote.example:8080/a.png?x=1"))
}

func TestNewSigner_RefusesAShortSecret(t *testing.T) {
	_, err := NewSigner([]byte("short"))
	require.Error(t, err)
}

func FuzzVerify(f *testing.F) {

	signer, _ := NewSigner([]byte("0123456789abcdef0123456789abcdef"))
	f.Add(signer.Token("https://remote.example/a.png", Avatar, testNow))
	f.Add("v1.avatar.0.aaaa.bbbb")

	f.Fuzz(func(t *testing.T, token string) {
		rawURL, _, err := signer.Verify(token, testNow)

		// Whatever is accepted must be an address that could have been signed
		if err == nil {
			require.True(t, Proxyable(rawURL))
		}
	})
}

// ---- redrawing pictures ----

func testPNG(t *testing.T, width int, height int, alpha uint8) []byte {
	t.Helper()
	canvas := image.NewNRGBA(image.Rect(0, 0, width, height))
	for x := range width {
		for y := range height {
			canvas.SetNRGBA(x, y, color.NRGBA{R: 200, G: uint8(x % 256), B: 30, A: alpha})
		}
	}
	var buffer bytes.Buffer
	require.NoError(t, png.Encode(&buffer, canvas))
	return buffer.Bytes()
}

func decodeConfig(t *testing.T, data []byte) (image.Config, string) {
	t.Helper()
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	require.NoError(t, err)
	return config, format
}

func TestNormalize_ShrinksAndRedraws(t *testing.T) {

	result, err := Normalize(context.Background(), testPNG(t, 2000, 1000, 255), Avatar)
	require.NoError(t, err)

	config, format := decodeConfig(t, result.Body)
	require.Equal(t, "jpeg", format, "an opaque picture becomes a JPEG")
	require.Equal(t, "image/jpeg", result.ContentType)
	require.Equal(t, 512, config.Width)
	require.Equal(t, 256, config.Height)
}

func TestNormalize_KeepsTransparencyAsPNG(t *testing.T) {

	result, err := Normalize(context.Background(), testPNG(t, 64, 64, 100), Avatar)
	require.NoError(t, err)

	_, format := decodeConfig(t, result.Body)
	require.Equal(t, "png", format)
	require.Equal(t, "image/png", result.ContentType)
}

func TestNormalize_SmallPictureIsNotEnlarged(t *testing.T) {

	result, err := Normalize(context.Background(), testPNG(t, 40, 30, 255), Preview)
	require.NoError(t, err)

	config, _ := decodeConfig(t, result.Body)
	require.Equal(t, 40, config.Width)
	require.Equal(t, 30, config.Height)
}

func TestNormalize_PurposeSetsTheBound(t *testing.T) {

	data := testPNG(t, 1800, 600, 255)

	header, err := Normalize(context.Background(), data, Header)
	require.NoError(t, err)
	config, _ := decodeConfig(t, header.Body)
	require.Equal(t, 1600, config.Width)

	avatar, err := Normalize(context.Background(), data, Avatar)
	require.NoError(t, err)
	config, _ = decodeConfig(t, avatar.Body)
	require.Equal(t, 512, config.Width)
}

// A picture can carry text after its image data, or metadata inside it.  None of it may come out.
func TestNormalize_DropsEverythingButPixels(t *testing.T) {

	secret := "<script>alert('polyglot')</script>GPS:51.5,-0.12"

	// PNG with trailing data and a text chunk
	original := testPNG(t, 20, 20, 255)
	polyglot := append(append([]byte{}, original...), []byte(secret)...)

	// JPEG with a comment segment carrying the same text
	var jpegBuffer bytes.Buffer
	require.NoError(t, jpeg.Encode(&jpegBuffer, image.NewRGBA(image.Rect(0, 0, 20, 20)), nil))
	jpegBytes := jpegBuffer.Bytes()
	comment := append([]byte{0xFF, 0xFE, 0x00, byte(len(secret) + 2)}, []byte(secret)...)
	withComment := append(append(append([]byte{}, jpegBytes[:2]...), comment...), jpegBytes[2:]...)

	for name, data := range map[string][]byte{"png with trailing html": polyglot, "jpeg with comment": withComment} {
		require.Contains(t, string(data), "GPS:", name)

		result, err := Normalize(context.Background(), data, Avatar)
		require.NoError(t, err, name)
		require.NotContains(t, string(result.Body), "GPS:", name)
		require.NotContains(t, string(result.Body), "<script", name)
	}
}

func TestNormalize_AnimatedGIFBecomesItsFirstFrame(t *testing.T) {

	palette := color.Palette{color.Black, color.White}
	frame := func(shade uint8) *image.Paletted {
		canvas := image.NewPaletted(image.Rect(0, 0, 8, 8), palette)
		for index := range canvas.Pix {
			canvas.Pix[index] = shade
		}
		return canvas
	}

	var buffer bytes.Buffer
	require.NoError(t, gif.EncodeAll(&buffer, &gif.GIF{Image: []*image.Paletted{frame(0), frame(1)}, Delay: []int{5, 5}}))

	result, err := Normalize(context.Background(), buffer.Bytes(), Avatar)
	require.NoError(t, err)

	decoded, _, err := image.Decode(bytes.NewReader(result.Body))
	require.NoError(t, err)
	red, _, _, _ := decoded.At(4, 4).RGBA()
	require.Less(t, red, uint32(0x2000), "the first frame is black")
}

// A 1x1 lossless WebP, so the WebP decoder is known to be wired in.
const tinyWebP = "UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA=="

func TestNormalize_DrawsWebP(t *testing.T) {

	data, err := base64.StdEncoding.DecodeString(tinyWebP)
	require.NoError(t, err)

	result, err := Normalize(context.Background(), data, Avatar)
	require.NoError(t, err)

	config, _ := decodeConfig(t, result.Body)
	require.Equal(t, 1, config.Width)
}

func TestNormalize_DrawsSVGAsARaster(t *testing.T) {

	svg := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><circle cx="5" cy="5" r="4" fill="#06c"/></svg>`

	result, err := Normalize(context.Background(), []byte(svg), Avatar)
	require.NoError(t, err)
	require.NotContains(t, string(result.Body), "<svg")

	config, _ := decodeConfig(t, result.Body)
	require.Equal(t, 512, config.Width)
}

func TestNormalize_RefusesHostileFiles(t *testing.T) {

	// A PNG that claims to be 60000 x 60000 pixels is about 14 GB once decoded.  Only its header is read.
	bomb := testPNG(t, 2, 2, 255)
	copy(bomb[16:20], []byte{0x00, 0x00, 0xEA, 0x60})
	copy(bomb[20:24], []byte{0x00, 0x00, 0xEA, 0x60})

	table := map[string][]byte{
		"html":                []byte("<html><script>alert(1)</script></html>"),
		"empty":               {},
		"text":                []byte("hello"),
		"svg with script":     []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"><script>alert(1)</script></svg>`),
		"svg fetching a host": []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"><image href="http://169.254.169.254/"/></svg>`),
		"pixel bomb":          bomb,
		"truncated png":       testPNG(t, 30, 30, 255)[:60],
		"bmp":                 append([]byte("BM"), make([]byte, 100)...),
		"over the byte limit": append(testPNG(t, 4, 4, 255), make([]byte, int(limitsFor(Avatar).maxBytes))...),
		"too many pixels":     testPNG(t, 2100, 2100, 255), // 4.4 MP, over the avatar limit
	}

	for name, data := range table {
		result, err := Normalize(context.Background(), data, Avatar)
		require.ErrorIs(t, err, ErrUnsupported, name)
		require.Nil(t, result, name)
	}
}

func FuzzNormalize(f *testing.F) {

	f.Add([]byte("<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 1 1\"/>"))
	f.Add([]byte("\x89PNG\r\n\x1a\n"))
	f.Add([]byte("GIF89a"))
	f.Add([]byte("RIFF\x00\x00\x00\x00WEBP"))

	f.Fuzz(func(t *testing.T, data []byte) {

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		result, err := Normalize(ctx, data, Avatar)

		if err != nil {
			require.Nil(t, result)
			return
		}

		config, _, err := image.DecodeConfig(bytes.NewReader(result.Body))
		require.NoError(t, err)
		require.LessOrEqual(t, config.Width, limitsFor(Avatar).maxSide)
		require.LessOrEqual(t, config.Height, limitsFor(Avatar).maxSide)
	})
}

// ---- the proxy ----

// newTestProxy returns a Proxy whose downloads come from a function, with a clock the test controls.
func newTestProxy(download func(rawURL string) ([]byte, error)) (*Proxy, *atomic.Int64, *time.Time) {

	var downloads atomic.Int64
	clock := testNow

	proxy := New()
	proxy.now = func() time.Time { return clock }
	proxy.fetch = func(_ context.Context, rawURL string, _ int64, _ bool) ([]byte, error) {
		downloads.Add(1)
		return download(rawURL)
	}

	return proxy, &downloads, &clock
}

func TestProxy_CachesPicturesAndFailures(t *testing.T) {

	good := testPNG(t, 30, 30, 255)

	proxy, downloads, clock := newTestProxy(func(rawURL string) ([]byte, error) {
		if strings.Contains(rawURL, "missing") {
			return nil, fmt.Errorf("404")
		}
		return good, nil
	})

	ctx := context.Background()

	first, err := proxy.Get(ctx, "https://remote.example/a.png", Avatar, false)
	require.NoError(t, err)
	require.NotEmpty(t, first.ETag)

	second, err := proxy.Get(ctx, "https://remote.example/a.png", Avatar, false)
	require.NoError(t, err)
	require.Equal(t, first.ETag, second.ETag)
	require.Equal(t, int64(1), downloads.Load(), "the second reader is served from the cache")

	// The same address for another purpose is another picture
	_, err = proxy.Get(ctx, "https://remote.example/a.png", Header, false)
	require.NoError(t, err)
	require.Equal(t, int64(2), downloads.Load())

	// A failure is remembered too, and for a shorter time
	_, err = proxy.Get(ctx, "https://remote.example/missing.png", Avatar, false)
	require.ErrorIs(t, err, ErrUnavailable)
	_, err = proxy.Get(ctx, "https://remote.example/missing.png", Avatar, false)
	require.ErrorIs(t, err, ErrUnavailable)
	require.Equal(t, int64(3), downloads.Load(), "a broken picture is fetched once, not once per reader")

	*clock = clock.Add(negativeTTL + time.Second)
	_, _ = proxy.Get(ctx, "https://remote.example/missing.png", Avatar, false)
	require.Equal(t, int64(4), downloads.Load(), "a failure is tried again after its time")

	*clock = clock.Add(positiveTTL)
	_, err = proxy.Get(ctx, "https://remote.example/a.png", Avatar, false)
	require.NoError(t, err)
	require.Equal(t, int64(5), downloads.Load(), "a picture is fetched again after its time")
}

func TestProxy_SharesOneDownloadBetweenSimultaneousReaders(t *testing.T) {

	release := make(chan struct{})
	good := testPNG(t, 30, 30, 255)

	proxy, downloads, _ := newTestProxy(func(string) ([]byte, error) {
		<-release
		return good, nil
	})

	var group sync.WaitGroup
	errs := make(chan error, 20)

	for range 20 {
		group.Add(1)
		go func() {
			defer group.Done()
			_, err := proxy.Get(context.Background(), "https://remote.example/a.png", Avatar, false)
			errs <- err
		}()
	}

	require.Eventually(t, func() bool { return downloads.Load() == 1 }, 5*time.Second, 5*time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	close(release)
	group.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}

	require.Equal(t, int64(1), downloads.Load())
}

func TestProxy_RefusesOddPortsUnlessPrivateNetworksAreAllowed(t *testing.T) {

	good := testPNG(t, 10, 10, 255)
	proxy, downloads, _ := newTestProxy(func(string) ([]byte, error) { return good, nil })

	_, err := proxy.Get(context.Background(), "https://remote.example:6379/a.png", Avatar, false)
	require.ErrorIs(t, err, ErrUnavailable)
	require.Equal(t, int64(0), downloads.Load(), "nothing is fetched from a port that is not the web's")

	_, err = proxy.Get(context.Background(), "https://remote.example:8443/a.png", Avatar, true)
	require.NoError(t, err)
}

func TestProxy_LimitsWhatOneHostSees(t *testing.T) {

	release := make(chan struct{})
	good := testPNG(t, 10, 10, 255)

	proxy, downloads, clock := newTestProxy(func(string) ([]byte, error) {
		<-release
		return good, nil
	})

	results := make(chan error, hostInFlight+1)

	for index := range hostInFlight {
		go func() {
			_, err := proxy.Get(context.Background(), fmt.Sprintf("https://slow.example/%d.png", index), Avatar, false)
			results <- err
		}()
	}

	require.Eventually(t, func() bool { return downloads.Load() == hostInFlight }, 5*time.Second, 5*time.Millisecond)

	// One more picture from the same host is refused at once, and is not remembered as broken
	_, err := proxy.Get(context.Background(), "https://slow.example/extra.png", Avatar, false)
	require.ErrorIs(t, err, ErrBusy)

	// A different host is not affected
	other := make(chan error, 1)
	go func() {
		_, err := proxy.Get(context.Background(), "https://fast.example/a.png", Avatar, false)
		other <- err
	}()

	require.Eventually(t, func() bool { return downloads.Load() == hostInFlight+1 }, 5*time.Second, 5*time.Millisecond)
	close(release)
	require.NoError(t, <-other)

	for range hostInFlight {
		require.NoError(t, <-results)
	}

	_, err = proxy.Get(context.Background(), "https://slow.example/extra.png", Avatar, false)
	require.NoError(t, err, "the refusal was not cached")

	// A host over its rate for the window is refused until the window ends
	for index := range hostPerWindow {
		_, _ = proxy.Get(context.Background(), fmt.Sprintf("https://busy.example/%d.png", index), Avatar, false)
	}

	_, err = proxy.Get(context.Background(), "https://busy.example/over.png", Avatar, false)
	require.ErrorIs(t, err, ErrBusy)

	*clock = clock.Add(hostWindow)
	_, err = proxy.Get(context.Background(), "https://busy.example/over.png", Avatar, false)
	require.NoError(t, err)
}

func TestHostLimiter_TableStaysBounded(t *testing.T) {

	limiter := newHostLimiter(2, 10, time.Minute, 3)

	for _, host := range []string{"a", "b", "c"} {
		require.True(t, limiter.acquire(host, testNow))
	}

	require.False(t, limiter.acquire("d", testNow), "a fourth host has to wait while three are busy")

	for _, host := range []string{"a", "b", "c"} {
		limiter.release(host)
	}

	require.True(t, limiter.acquire("d", testNow.Add(2*time.Minute)), "idle hosts are forgotten to make room")
	require.LessOrEqual(t, len(limiter.hosts), 3)
}

func TestCache_StaysInsideItsBounds(t *testing.T) {

	store := newCache(100, 5)

	for index := range 20 {
		store.put(&entry{key: fmt.Sprint(index), size: 30, expires: testNow.Add(time.Hour), result: &Result{}})
	}

	require.LessOrEqual(t, store.len(), 3, "100 bytes holds three 30-byte entries")
	require.LessOrEqual(t, store.bytes, 100)
	require.NotNil(t, store.get("19", testNow), "the newest survives")
	require.Nil(t, store.get("0", testNow), "the oldest is gone")

	store.put(&entry{key: "huge", size: 101, expires: testNow.Add(time.Hour), result: &Result{}})
	require.Nil(t, store.get("huge", testNow), "an entry bigger than the cache is not kept")
	require.NotNil(t, store.get("19", testNow), "and it does not push out what is already there")
	require.Equal(t, 90, store.bytes)
}

// ---- over the network ----

func pictureServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func TestProxy_FetchesThroughTheGuardedClient(t *testing.T) {

	var seen http.Header
	good := testPNG(t, 40, 40, 255)

	server := pictureServer(t, func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		w.Header().Set("Content-Type", "text/html") // the claim is ignored: the bytes decide
		_, _ = w.Write(good)
	})

	proxy := New()
	picture, err := proxy.Get(context.Background(), server.URL+"/a", Avatar, true)

	require.NoError(t, err)
	require.Equal(t, "image/jpeg", picture.ContentType)
	require.Equal(t, "Emissary", seen.Get("User-Agent"))
	require.Empty(t, seen.Get("Referer"))
	require.Empty(t, seen.Get("Cookie"))
	require.Empty(t, seen.Get("Authorization"))
}

// The default guard refuses loopback and link-local addresses, so a remote profile cannot point the proxy at this server's network.
func TestProxy_DoesNotReachPrivateAddresses(t *testing.T) {

	var reached atomic.Bool

	server := pictureServer(t, func(w http.ResponseWriter, r *http.Request) {
		reached.Store(true)
		_, _ = w.Write(testPNG(t, 4, 4, 255))
	})

	proxy := New()

	for _, address := range []string{server.URL + "/a", "http://169.254.169.254/latest/meta-data/", "http://[::1]/a", "http://10.0.0.1/a"} {
		_, err := proxy.Get(context.Background(), address, Avatar, false)
		require.ErrorIs(t, err, ErrUnavailable, address)
	}

	require.False(t, reached.Load(), "the guard stops the connection before it is made")
}

// The download itself refuses private addresses, whatever the port rule says: this is the guard the proxy relies on for DNS rebinding and redirects.
func TestFetchRemote_GuardsPrivateAddresses(t *testing.T) {

	var reached atomic.Int64

	server := pictureServer(t, func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		_, _ = w.Write(testPNG(t, 4, 4, 255))
	})

	_, err := fetchRemote(context.Background(), server.URL+"/a", 1<<20, false)
	require.Error(t, err)
	require.Equal(t, int64(0), reached.Load(), "the connection is refused before it is made")

	body, err := fetchRemote(context.Background(), server.URL+"/a", 1<<20, true)
	require.NoError(t, err)
	require.NotEmpty(t, body)
	require.Equal(t, int64(1), reached.Load())

	_, err = fetchRemote(context.Background(), server.URL+"/a", 10, true)
	require.Error(t, err, "a download over the size limit is refused")
}

// blockedByAddressGuard returns TRUE if a download failed because the dialer refused the address, not for any other reason.
func blockedByAddressGuard(t *testing.T, err error) bool {
	t.Helper()
	require.Error(t, err)
	text, marshalError := json.Marshal(err)
	require.NoError(t, marshalError)
	return strings.Contains(string(text), "Blocked connection to non-public address")
}

// These addresses are on the standard ports, so the port rule lets them through and only the
// address guard can stop them.  With the guard off the connection would be attempted instead.
func TestFetchRemote_AddressGuardStopsPrivateHostsOnStandardPorts(t *testing.T) {

	for _, address := range []string{
		"http://127.0.0.1/a.png",
		"https://127.0.0.1/a.png",
		"http://localhost/a.png",
		"http://[::1]/a.png",
		"http://10.1.2.3/a.png",
		"http://192.168.1.1:80/a.png",
		"https://169.254.169.254/latest/meta-data/",
		"http://100.100.100.200/a.png",
	} {
		_, err := fetchRemote(context.Background(), address, 1<<20, false)
		require.True(t, blockedByAddressGuard(t, err), address)
		require.NotErrorIs(t, err, ErrUnavailable, address+": the port rule was not what stopped it")
	}
}

// A proxy named in the environment would be dialed in place of the picture's host, so the transport must not use one.
func TestGuardedTransport_IgnoresProxySettings(t *testing.T) {

	var viaProxy, direct atomic.Int64

	proxyServer := pictureServer(t, func(w http.ResponseWriter, r *http.Request) {
		viaProxy.Add(1)
	})

	target := pictureServer(t, func(w http.ResponseWriter, r *http.Request) {
		direct.Add(1)
	})

	proxyURL, err := url.Parse(proxyServer.URL)
	require.NoError(t, err)

	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = http.ProxyURL(proxyURL)

	get := func(transport http.RoundTripper) {
		request, err := http.NewRequest(http.MethodGet, target.URL+"/a.png", nil)
		require.NoError(t, err)
		response, err := transport.RoundTrip(request)
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
	}

	get(base)
	require.Equal(t, int64(1), viaProxy.Load(), "the control: this transport does use its proxy")
	require.Equal(t, int64(0), direct.Load())

	// Private addresses are allowed here only because the test server is on loopback, on an odd port
	get(guardedTransport(true)(base))

	require.Equal(t, int64(1), viaProxy.Load(), "the proxy was not used again")
	require.Equal(t, int64(1), direct.Load())

	stripped, ok := guardedTransport(false)(base).(portGuard).next.(*http.Transport)
	require.True(t, ok)
	require.Nil(t, stripped.Proxy, "the same holds when private addresses are not allowed")

	// The proxy-free copy is made once, so connections are still pooled
	require.Same(t, withoutProxy(base), withoutProxy(base))
}

func TestProxy_RefusesBigAndWrongDownloads(t *testing.T) {

	server := pictureServer(t, func(w http.ResponseWriter, r *http.Request) {

		switch r.URL.Path {

		case "/big":
			_, _ = w.Write(make([]byte, int(limitsFor(Avatar).maxBytes)+1))

		case "/html":
			w.Header().Set("Content-Type", "image/png") // lies
			_, _ = w.Write([]byte("<html><script>alert(1)</script></html>"))

		case "/error":
			http.Error(w, "nope", http.StatusInternalServerError)
		}
	})

	proxy := New()

	for _, path := range []string{"/big", "/html", "/error"} {
		_, err := proxy.Get(context.Background(), server.URL+path, Avatar, true)
		require.ErrorIs(t, err, ErrUnavailable, path)
	}
}

func TestProxy_CallerCanLeaveWithoutStoppingTheDownload(t *testing.T) {

	release := make(chan struct{})
	good := testPNG(t, 10, 10, 255)

	proxy, downloads, _ := newTestProxy(func(string) ([]byte, error) {
		<-release
		return good, nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err := proxy.Get(ctx, "https://remote.example/a.png", Avatar, false)
	require.ErrorIs(t, err, ErrBusy)

	close(release)

	require.Eventually(t, func() bool {
		_, err := proxy.Get(context.Background(), "https://remote.example/a.png", Avatar, false)
		return err == nil && downloads.Load() == 1
	}, 5*time.Second, 10*time.Millisecond, "the download finished anyway, and the next reader gets it")
}

// ---- orientation and redirects ----

// orientationFixture is a 3 by 2 picture whose six pixels are all different.
func orientationFixture() *image.NRGBA {
	canvas := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	for y := range 2 {
		for x := range 3 {
			canvas.SetNRGBA(x, y, color.NRGBA{R: uint8(10 * (y*3 + x + 1)), A: 255})
		}
	}
	return canvas
}

// readReds returns the red values of a picture, row by row, so a layout can be compared as a grid.
func readReds(source image.Image) [][]uint8 {
	bounds := source.Bounds()
	rows := make([][]uint8, bounds.Dy())
	for y := range rows {
		for x := range bounds.Dx() {
			r, _, _, _ := source.At(bounds.Min.X+x, bounds.Min.Y+y).RGBA()
			rows[y] = append(rows[y], uint8(r>>8))
		}
	}
	return rows
}

// Each of the eight EXIF orientations puts the stored pixels where the standard says they go.
func TestOrient_AppliesEveryOrientation(t *testing.T) {

	// The stored picture reads  10 20 30 / 40 50 60
	want := map[int][][]uint8{
		1: {{10, 20, 30}, {40, 50, 60}},
		2: {{30, 20, 10}, {60, 50, 40}},
		3: {{60, 50, 40}, {30, 20, 10}},
		4: {{40, 50, 60}, {10, 20, 30}},
		5: {{10, 40}, {20, 50}, {30, 60}},
		6: {{40, 10}, {50, 20}, {60, 30}},
		7: {{60, 30}, {50, 20}, {40, 10}},
		8: {{30, 60}, {20, 50}, {10, 40}},
	}

	for orientation, grid := range want {
		require.Equal(t, grid, readReds(orient(orientationFixture(), orientation)), "orientation %d", orientation)
	}

	// A value outside 1 to 8 leaves the picture alone
	require.Equal(t, want[1], readReds(orient(orientationFixture(), 0)))
	require.Equal(t, want[1], readReds(orient(orientationFixture(), 9)))
}

// withOrientation returns a JPEG with an EXIF block that carries an orientation.
func withOrientation(t *testing.T, jpegData []byte, orientation uint16, littleEndian bool) []byte {
	t.Helper()
	return withEXIFBlock(jpegData, exifBlock(orientation, littleEndian))
}

func exifBlock(orientation uint16, littleEndian bool) []byte {
	var order interface {
		binary.ByteOrder
		binary.AppendByteOrder
	} = binary.BigEndian
	label := "MM"
	if littleEndian {
		order = binary.LittleEndian
		label = "II"
	}
	tiff := []byte(label)
	tiff = order.AppendUint16(tiff, 42)
	tiff = order.AppendUint32(tiff, 8)
	tiff = order.AppendUint16(tiff, 1)      // one entry
	tiff = order.AppendUint16(tiff, 0x0112) // orientation
	tiff = order.AppendUint16(tiff, 3)      // SHORT
	tiff = order.AppendUint32(tiff, 1)
	tiff = order.AppendUint16(tiff, orientation)
	tiff = append(tiff, 0, 0)
	tiff = order.AppendUint32(tiff, 0) // no next directory
	return append([]byte("Exif\x00\x00"), tiff...)
}

func withEXIFBlock(jpegData []byte, block []byte) []byte {
	segment := []byte{0xFF, 0xE1, byte((len(block) + 2) >> 8), byte(len(block) + 2)}
	segment = append(segment, block...)
	result := append([]byte{}, jpegData[:2]...)
	result = append(result, segment...)
	return append(result, jpegData[2:]...)
}

// halvesJPEG is a wide picture, red on the left and blue on the right.
func halvesJPEG(t *testing.T) []byte {
	t.Helper()
	canvas := image.NewNRGBA(image.Rect(0, 0, 64, 32))
	for y := range 32 {
		for x := range 64 {
			if x < 32 {
				canvas.SetNRGBA(x, y, color.NRGBA{R: 255, A: 255})
			} else {
				canvas.SetNRGBA(x, y, color.NRGBA{B: 255, A: 255})
			}
		}
	}
	var buffer bytes.Buffer
	require.NoError(t, jpeg.Encode(&buffer, canvas, &jpeg.Options{Quality: 95}))
	return buffer.Bytes()
}

// A sideways-tagged photo comes out upright: tag 6 means "turn a quarter clockwise", so the left half ends up on top.
func TestNormalize_AppliesJPEGOrientation(t *testing.T) {

	for _, littleEndian := range []bool{false, true} {

		tagged := withOrientation(t, halvesJPEG(t), 6, littleEndian)
		require.Equal(t, 6, jpegOrientation(tagged))

		result, err := Normalize(context.Background(), tagged, Avatar)
		require.NoError(t, err)

		decoded, _, err := image.Decode(bytes.NewReader(result.Body))
		require.NoError(t, err)

		require.Equal(t, 32, decoded.Bounds().Dx())
		require.Equal(t, 64, decoded.Bounds().Dy())

		topRed, _, topBlue, _ := decoded.At(16, 8).RGBA()
		bottomRed, _, bottomBlue, _ := decoded.At(16, 56).RGBA()
		require.Greater(t, topRed, topBlue, "the left half is on top")
		require.Greater(t, bottomBlue, bottomRed, "the right half is on the bottom")
	}

	// Without a tag the picture stays as stored
	result, err := Normalize(context.Background(), halvesJPEG(t), Avatar)
	require.NoError(t, err)
	config, _ := decodeConfig(t, result.Body)
	require.Equal(t, 64, config.Width)
}

// The reader trusts nothing in the file: damaged or odd blocks mean "as stored", and none of them panic.
func TestJPEGOrientation_ToleratesDamagedFiles(t *testing.T) {

	base := halvesJPEG(t)
	good := exifBlock(6, false)

	cut := func(block []byte, size int) []byte { return block[:size] }

	badCount := bytes.Clone(good)
	badCount[len("Exif\x00\x00")+10] = 0xFF // entry count far larger than the block
	badCount[len("Exif\x00\x00")+11] = 0xFF

	badOffset := bytes.Clone(good)
	badOffset[len("Exif\x00\x00")+7] = 0xFF // first directory points past the end

	badValue := exifBlock(9, false)
	wrongType := bytes.Clone(good)
	wrongType[len("Exif\x00\x00")+13] = 4 // type LONG instead of SHORT

	cases := map[string][]byte{
		"not a jpeg":          []byte("GIF89a"),
		"empty":               nil,
		"no exif":             base,
		"truncated header":    withEXIFBlock(base, cut(good, 9)),
		"truncated entries":   withEXIFBlock(base, cut(good, len(good)-8)),
		"huge entry count":    withEXIFBlock(base, badCount),
		"offset past the end": withEXIFBlock(base, badOffset),
		"value out of range":  withEXIFBlock(base, badValue),
		"wrong value type":    withEXIFBlock(base, wrongType),
		"not exif":            withEXIFBlock(base, append([]byte("Nope\x00\x00"), good[6:]...)),
		"cut inside segment":  withEXIFBlock(base, good)[:12],
	}

	for name, data := range cases {
		require.Equal(t, 1, jpegOrientation(data), name)
	}

	// A segment that claims more bytes than the file has
	lying := append([]byte{0xFF, 0xD8, 0xFF, 0xE1, 0xFF, 0xFF}, good...)
	require.Equal(t, 1, jpegOrientation(lying))
}

// The standard-port rule holds for every request the download makes, so a redirect cannot move it to another port.
func TestPortGuard_RefusesOddPortsOnEveryHop(t *testing.T) {

	var reached []string

	next := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		reached = append(reached, request.URL.String())
		return &http.Response{StatusCode: 200, Body: http.NoBody, Request: request}, nil
	})

	guarded := portGuard{next: next}

	for _, address := range []string{"https://example.com/a.png", "http://example.com/a.png", "https://example.com:443/a.png", "http://example.com:80/a.png"} {
		request, _ := http.NewRequest(http.MethodGet, address, nil)
		response, err := guarded.RoundTrip(request)
		require.NoError(t, err, address)
		require.NoError(t, response.Body.Close())
	}

	require.Len(t, reached, 4)

	for _, address := range []string{"https://example.com:8443/a.png", "http://example.com:8080/a.png", "https://example.com:22/"} {
		request, _ := http.NewRequest(http.MethodGet, address, nil)
		_, err := guarded.RoundTrip(request) //nolint:bodyclose // refused: there is no response
		require.ErrorIs(t, err, ErrUnavailable, address)
	}

	require.Len(t, reached, 4, "nothing was sent to an odd port")

	// Private networks allowed (development) lifts the rule
	request, _ := http.NewRequest(http.MethodGet, "http://localhost:8080/a.png", nil)
	response, err := portGuard{next: next, allowPrivate: true}.RoundTrip(request)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

// The guard is installed on the real download: a redirect to an odd port ends the transfer.  The first
// hop is on a standard port (80, on a public address that is not reached), so this uses a client wired like fetchRemote's.
func TestFetchRemote_UsesThePortGuard(t *testing.T) {

	var hops []string

	next := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		hops = append(hops, request.URL.Host)
		if request.URL.Port() == "" {
			header := http.Header{"Location": []string{"https://example.com:8443/next.png"}}
			return &http.Response{StatusCode: http.StatusFound, Header: header, Body: http.NoBody, Request: request}, nil
		}
		return &http.Response{StatusCode: 200, Body: http.NoBody, Request: request}, nil
	})

	client := &http.Client{Transport: portGuard{next: next}}
	request, _ := http.NewRequest(http.MethodGet, "https://example.com/start.png", nil)

	response, err := client.Do(request) //nolint:bodyclose // refused: there is no response
	require.Nil(t, response)
	require.ErrorIs(t, err, ErrUnavailable)
	require.Equal(t, []string{"example.com"}, hops, "the odd-port hop was never sent")
}

// fetchRemote installs the port guard.  The test server listens on a loopback address and an odd port, so
// the private-address check would also refuse it, but only the port guard answers with ErrUnavailable.
func TestFetchRemote_RefusesAnOddPort(t *testing.T) {

	var hits atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
	}))
	defer server.Close()

	_, err := fetchRemote(context.Background(), server.URL+"/a.png", 1<<20, false)

	require.ErrorIs(t, err, ErrUnavailable)
	require.Zero(t, hits.Load())
}

// ---- media pictures and animated GIFs ----

// animatedTestGIF makes a GIF with the given number of 8x8 frames, each a different shade, and a delay of 3 + index.
func animatedTestGIF(t *testing.T, frames int, side int) []byte {
	t.Helper()
	return animatedTestGIFSized(t, frames, side, side)
}

// animatedTestGIFSized is animatedTestGIF with a canvas that need not be square, so a test about a side
// limit can use a thin picture and stay quick
func animatedTestGIFSized(t *testing.T, frames int, width int, height int) []byte {
	t.Helper()

	palette := color.Palette{color.Black, color.White, color.RGBA{R: 255, A: 255}}
	animation := &gif.GIF{LoopCount: 2}

	for index := range frames {
		canvas := image.NewPaletted(image.Rect(0, 0, width, height), palette)
		for pixel := range canvas.Pix {
			canvas.Pix[pixel] = uint8(index % 3) // #nosec G115 -- the remainder is 0 to 2
		}
		animation.Image = append(animation.Image, canvas)
		animation.Delay = append(animation.Delay, 3+index)
	}

	var buffer bytes.Buffer
	require.NoError(t, gif.EncodeAll(&buffer, animation))
	return buffer.Bytes()
}

// craftedGIF builds a GIF that claims a number of frames of a given size and has no picture data
// in them.  It is a few hundred bytes, so it only shows how the scanner counts.
func craftedGIF(frames int, width uint16, height uint16) []byte {

	data := []byte("GIF89a")
	data = append(data, 0x08, 0x00, 0x08, 0x00, 0x00, 0x00, 0x00) // an 8x8 screen with no color table

	for range frames {
		data = append(data, 0x2C, 0, 0, 0, 0, byte(width), byte(width>>8), byte(height), byte(height>>8), 0x00)
		data = append(data, 0x02, 0x00) // minimum code size and an empty run of data
	}

	return append(data, 0x3B)
}

func TestNormalize_MediaKeepsAnAnimatedGIFAnimated(t *testing.T) {

	data := animatedTestGIF(t, 4, 8)

	result, err := Normalize(context.Background(), data, Media)
	require.NoError(t, err)
	require.Equal(t, "image/gif", result.ContentType)

	decoded, err := gif.DecodeAll(bytes.NewReader(result.Body))
	require.NoError(t, err)
	require.Len(t, decoded.Image, 4)
	require.Equal(t, []int{3, 4, 5, 6}, decoded.Delay)
	require.Equal(t, 2, decoded.LoopCount)
}

func TestNormalize_MediaDropsGIFComments(t *testing.T) {

	data := animatedTestGIF(t, 2, 8)
	comment := []byte{0x21, 0xFE, 0x0A}
	comment = append(comment, []byte("GPS:51.5,-")...)
	comment = append(comment, 0x00)

	// Put the comment before the first picture, after the screen descriptor and color table
	insert := bytes.IndexByte(data, 0x2C)
	require.Positive(t, insert)
	withComment := append(append(append([]byte{}, data[:insert]...), comment...), data[insert:]...)
	require.Contains(t, string(withComment), "GPS:")

	result, err := Normalize(context.Background(), withComment, Media)
	require.NoError(t, err)
	require.NotContains(t, string(result.Body), "GPS:")
}

func TestNormalize_OtherPurposesStillFlattenAnAnimatedGIF(t *testing.T) {

	data := animatedTestGIF(t, 4, 8)

	for _, purpose := range []Purpose{Avatar, Header, Preview} {
		result, err := Normalize(context.Background(), data, purpose)
		require.NoError(t, err, purpose)
		require.NotEqual(t, "image/gif", result.ContentType, purpose)
	}
}

func TestNormalize_MediaFlattensASingleFrameGIF(t *testing.T) {

	result, err := Normalize(context.Background(), animatedTestGIF(t, 1, 8), Media)
	require.NoError(t, err)
	require.NotEqual(t, "image/gif", result.ContentType)
}

func TestNormalize_MediaFlattensAnAnimatedGIFWithTooManyFrames(t *testing.T) {

	result, err := Normalize(context.Background(), animatedTestGIF(t, gifMaxFrames+1, 2), Media)
	require.NoError(t, err)
	require.NotEqual(t, "image/gif", result.ContentType, "over the frame limit, so only the first frame is kept")

	result, err = Normalize(context.Background(), animatedTestGIF(t, gifMaxFrames, 2), Media)
	require.NoError(t, err)
	require.Equal(t, "image/gif", result.ContentType, "exactly at the limit still animates")
}

func TestNormalize_MediaFlattensAnAnimatedGIFThatIsTooBig(t *testing.T) {

	// A canvas wider than the media side limit is scaled down as a still
	result, err := Normalize(context.Background(), animatedTestGIFSized(t, 2, 2100, 8), Media)
	require.NoError(t, err)
	require.NotEqual(t, "image/gif", result.ContentType)

	config, _ := decodeConfig(t, result.Body)
	require.Equal(t, 2048, config.Width)
}

func TestScanGIF_CountsFramesWithoutDecoding(t *testing.T) {

	frames, ok := scanGIF(animatedTestGIF(t, 5, 8), gifMaxFrames, gifMaxArea)
	require.True(t, ok)
	require.Equal(t, 5, frames)

	frames, ok = scanGIF(craftedGIF(3, 8, 8), gifMaxFrames, gifMaxArea)
	require.True(t, ok)
	require.Equal(t, 3, frames)
}

func TestScanGIF_RefusesTooManyFramesInFewBytes(t *testing.T) {

	data := craftedGIF(5000, 1, 1)
	require.Less(t, len(data), 100_000)

	_, ok := scanGIF(data, gifMaxFrames, gifMaxArea)
	require.False(t, ok)

	// The same bytes through Normalize come back as a still or an error, never an animation
	result, err := Normalize(context.Background(), data, Media)
	if err == nil {
		require.NotEqual(t, "image/gif", result.ContentType)
	}
}

func TestScanGIF_RefusesTooMuchAreaInFewBytes(t *testing.T) {

	// Three frames of 65535 x 65535 are a few dozen bytes
	data := craftedGIF(3, 65535, 65535)
	require.Less(t, len(data), 100)

	_, ok := scanGIF(data, gifMaxFrames, gifMaxArea)
	require.False(t, ok)

	// Just under the limit is counted, just over is not
	_, ok = scanGIF(craftedGIF(1, 8000, 8000), gifMaxFrames, gifMaxArea)
	require.True(t, ok)
	_, ok = scanGIF(craftedGIF(2, 8000, 4001), gifMaxFrames, gifMaxArea)
	require.False(t, ok)
}

func TestScanGIF_RefusesMalformedFiles(t *testing.T) {

	good := animatedTestGIF(t, 3, 8)

	table := map[string][]byte{
		"empty":             nil,
		"not a gif":         []byte("PNG\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"),
		"header only":       good[:13],
		"cut mid picture":   good[:len(good)/2],
		"no trailer":        good[:len(good)-1],
		"unknown block":     append(append([]byte{}, good[:13]...), 0x99, 0x3B),
		"no pictures":       append(append([]byte{}, good[:13]...), 0x3B),
		"sub-block too far": append(append([]byte{}, good[:13]...), 0x21, 0xFE, 0xFF, 0x01),
	}

	for name, data := range table {
		_, ok := scanGIF(data, gifMaxFrames, gifMaxArea)
		require.False(t, ok, name)
	}
}

func FuzzScanGIF(f *testing.F) {
	f.Add(craftedGIF(2, 8, 8))
	f.Add([]byte("GIF89a"))

	f.Fuzz(func(t *testing.T, data []byte) {
		frames, ok := scanGIF(data, gifMaxFrames, gifMaxArea)
		if ok {
			require.Positive(t, frames)
			require.LessOrEqual(t, frames, gifMaxFrames)
		}
	})
}

func TestNormalize_MediaRedrawsPicturesAtItsOwnBound(t *testing.T) {

	// Media keeps pictures up to 2048 on a side, where a preview stops at 1280
	data := testPNG(t, 2100, 16, 255)

	result, err := Normalize(context.Background(), data, Media)
	require.NoError(t, err)
	config, _ := decodeConfig(t, result.Body)
	require.Equal(t, 2048, config.Width)

	preview, err := Normalize(context.Background(), data, Preview)
	require.NoError(t, err)
	config, _ = decodeConfig(t, preview.Body)
	require.Equal(t, 1280, config.Width)

	var buffer bytes.Buffer
	require.NoError(t, jpeg.Encode(&buffer, image.NewRGBA(image.Rect(0, 0, 2500, 8)), nil))
	redrawn, err := Normalize(context.Background(), buffer.Bytes(), Media)
	require.NoError(t, err)
	require.Equal(t, "image/jpeg", redrawn.ContentType)
	config, _ = decodeConfig(t, redrawn.Body)
	require.Equal(t, 2048, config.Width)
}

func TestNormalize_MediaStopsWhenTheContextIsDone(t *testing.T) {

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result, err := Normalize(ctx, animatedTestGIF(t, 3, 8), Media)
	require.Error(t, err)
	require.Nil(t, result)
}

// Cancelling while the frames are being decoded must stop the animated path before it re-encodes.
func TestNormalize_MediaStopsBetweenGIFDecodeAndEncode(t *testing.T) {

	ctx, cancel := context.WithCancel(context.Background())
	original := decodeGIF

	decodeGIF = func(reader io.Reader) (*gif.GIF, error) {
		defer cancel()
		return original(reader)
	}
	defer func() { decodeGIF = original }()

	result, err := Normalize(ctx, animatedTestGIF(t, 3, 8), Media)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, result)
}

func TestLimitsFor_MediaAcceptsWhatMastodonAccepts(t *testing.T) {

	require.Equal(t, int64(16<<20), limitsFor(Media).maxBytes)
	require.Equal(t, int64(16_000_000), limitsFor(Media).maxPixels)

	// A cached copy at the byte limit still fits in the cache with room for others
	require.Less(t, limitsFor(Media).maxBytes*2, int64(cacheBytes))
}
