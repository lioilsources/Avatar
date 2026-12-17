package worker

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png" // dekodér PNG pro zmenšení fotky
	"io"
	"net/http"
	"strings"
	"time"
)

// VL je vision model na GPU stroji (OpenAI-kompatibilní server, vLLM).
type VL interface {
	// Describe pošle modelu fotku a zadání a vrátí text odpovědi.
	Describe(ctx context.Context, prompt string, photo []byte) (string, error)
}

// VLClient volá /v1/chat/completions. Na GPU stroji je dostupný přes
// ssh tunel stejně jako ComfyUI.
type VLClient struct {
	BaseURL string
	Model   string
	HTTP    *http.Client
}

func NewVLClient(baseURL, model string, timeout time.Duration) *VLClient {
	return &VLClient{BaseURL: strings.TrimRight(baseURL, "/"), Model: model, HTTP: &http.Client{Timeout: timeout}}
}

type vlPart struct {
	Type     string      `json:"type"`
	Text     string      `json:"text,omitempty"`
	ImageURL *vlImageURL `json:"image_url,omitempty"`
}

type vlImageURL struct {
	URL string `json:"url"`
}

type vlMessage struct {
	Role    string   `json:"role"`
	Content []vlPart `json:"content"`
}

type vlRequest struct {
	Model       string      `json:"model"`
	Messages    []vlMessage `json:"messages"`
	Temperature float64     `json:"temperature"`
	MaxTokens   int         `json:"max_tokens"`
}

type vlResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

func (c *VLClient) Describe(ctx context.Context, prompt string, photo []byte) (string, error) {
	data, mime := shrinkPhoto(photo, vlMaxSide)
	body, err := json.Marshal(vlRequest{
		Model:       c.Model,
		Temperature: 0,
		MaxTokens:   200,
		Messages: []vlMessage{{Role: "user", Content: []vlPart{
			{Type: "image_url", ImageURL: &vlImageURL{URL: "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)}},
			{Type: "text", Text: prompt},
		}}},
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("vision model: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("vision model vrátil %d: %s", resp.StatusCode, bytes.TrimSpace(msg))
	}
	var out vlResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return "", fmt.Errorf("odpověď vision modelu: %w", err)
	}
	if len(out.Choices) == 0 {
		return "", fmt.Errorf("vision model nevrátil žádnou odpověď")
	}
	return out.Choices[0].Message.Content, nil
}

// vlMaxSide je delší strana fotky pro vision model. Qwen2.5-VL bere
// obrázek v nativním rozlišení a selfie z telefonu by spálila tisíce
// tokenů kontextu; na vlasy a brýle stačí tohle.
const vlMaxSide = 1024

// shrinkPhoto zmenší fotku na maxSide a vrátí ji jako JPEG. Formát, který
// Go neumí dekódovat (webp), jde beze změny se svým MIME typem.
func shrinkPhoto(data []byte, maxSide int) ([]byte, string) {
	mime := http.DetectContentType(data)
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return data, mime
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= maxSide && h <= maxSide && mime == "image/jpeg" {
		return data, mime
	}
	scale := 1.0
	if w > h && w > maxSide {
		scale = float64(maxSide) / float64(w)
	} else if h >= w && h > maxSide {
		scale = float64(maxSide) / float64(h)
	}
	nw, nh := max(1, int(float64(w)*scale)), max(1, int(float64(h)*scale))
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	// Průměr přes zdrojový blok: bez něj by zmenšení dělalo moaré
	// a model by mohl číst vlasy a vousy ze šumu.
	for y := range nh {
		sy0, sy1 := b.Min.Y+y*h/nh, b.Min.Y+max((y+1)*h/nh, y*h/nh+1)
		for x := range nw {
			sx0, sx1 := b.Min.X+x*w/nw, b.Min.X+max((x+1)*w/nw, x*w/nw+1)
			var r, g, bl, n uint64
			for sy := sy0; sy < sy1; sy++ {
				for sx := sx0; sx < sx1; sx++ {
					cr, cg, cb, _ := img.At(sx, sy).RGBA()
					r, g, bl, n = r+uint64(cr), g+uint64(cg), bl+uint64(cb), n+1
				}
			}
			i := dst.PixOffset(x, y)
			dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = uint8(r/n>>8), uint8(g/n>>8), uint8(bl/n>>8), 255
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 90}); err != nil {
		return data, mime
	}
	return buf.Bytes(), "image/jpeg"
}
