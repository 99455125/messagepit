package apiv1

import (
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/mail"
	"regexp"
	"strings"

	"github.com/coreydaley/messagepit/config"
	"github.com/coreydaley/messagepit/internal/storage"
)

const captureLimit = 32 << 20

type captureAttachment struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

type captureEmail struct {
	FromEmail   string              `json:"fromEmail"`
	Sender      string              `json:"sender"`
	To          string              `json:"toMail"`
	Cc          string              `json:"ccMail"`
	Subject     string              `json:"subject"`
	Content     string              `json:"content"`
	Attachments []captureAttachment `json:"attachments"`
}

type captureEmailResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	ID      string `json:"id,omitempty"`
}

type captureSMS struct {
	Phone   string `json:"phone"`
	Message string `json:"message"`
	Sender  string `json:"sender"`
}

type captureSMSResponse struct {
	Result string   `json:"result"`
	Msg    string   `json:"msg"`
	IDs    []string `json:"ids,omitempty"`
}

func CaptureEmailHandler(w http.ResponseWriter, r *http.Request) {
	if config.DemoMode {
		writeCaptureResponse(w, http.StatusForbidden, captureEmailResponse{Message: "Capture is disabled in demo mode"})
		return
	}
	var request captureEmail
	if status := readCaptureRequest(w, r, captureLimit, &request); status != http.StatusOK {
		writeCaptureResponse(w, status, captureEmailResponse{Message: "Invalid capture request"})
		return
	}
	data, err := request.sendRequest()
	if err != nil {
		writeCaptureResponse(w, http.StatusBadRequest, captureEmailResponse{Message: err.Error()})
		return
	}

	var authUser *string
	if user, _, ok := r.BasicAuth(); ok {
		authUser = &user
	}
	id, err := data.Send(r.RemoteAddr, authUser)
	if err != nil {
		writeCaptureResponse(w, http.StatusInternalServerError, captureEmailResponse{Message: "Email could not be captured"})
		return
	}
	writeCaptureResponse(w, http.StatusOK, captureEmailResponse{Success: true, Message: "Accepted", ID: id})
}

func (request captureEmail) sendRequest() (sendMessageParams, error) {
	from, err := mail.ParseAddress(request.FromEmail)
	if err != nil {
		return sendMessageParams{}, errors.New("invalid fromEmail")
	}
	to, err := mail.ParseAddressList(request.To)
	if err != nil {
		return sendMessageParams{}, errors.New("invalid toMail")
	}
	data := sendMessageParams{}
	data.Body.From.Name = request.Sender
	data.Body.From.Email = from.Address
	data.Body.Subject = request.Subject
	data.Body.HTML = request.Content
	seen := make(map[string]bool, len(to))
	for _, addr := range to {
		data.Body.To = append(data.Body.To, struct{ Name, Email string }{Name: addr.Name, Email: addr.Address})
		seen[addr.Address] = true
	}
	if strings.TrimSpace(request.Cc) != "" {
		cc, err := mail.ParseAddressList(request.Cc)
		if err != nil {
			return sendMessageParams{}, errors.New("invalid ccMail")
		}
		for _, addr := range cc {
			if !seen[addr.Address] {
				data.Body.Cc = append(data.Body.Cc, struct{ Name, Email string }{Name: addr.Name, Email: addr.Address})
				seen[addr.Address] = true
			}
		}
	}

	remaining := int64(captureLimit - len(request.Content))
	for _, attachment := range request.Attachments {
		if strings.TrimSpace(attachment.Name) == "" || strings.ContainsAny(attachment.Name, "\r\n") {
			return sendMessageParams{}, errors.New("invalid attachment name")
		}
		reader, err := gzip.NewReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(attachment.Content)))
		if err != nil {
			return sendMessageParams{}, errors.New("invalid compressed attachment")
		}
		content, err := io.ReadAll(io.LimitReader(reader, remaining+1))
		_ = reader.Close()
		if err != nil {
			return sendMessageParams{}, errors.New("invalid compressed attachment")
		}
		remaining -= int64(len(content))
		if remaining < 0 {
			return sendMessageParams{}, errors.New("decoded message exceeds the capture limit")
		}
		data.Body.Attachments = append(data.Body.Attachments, struct{ Content, Filename, ContentType, ContentID string }{
			Filename: attachment.Name, Content: base64.StdEncoding.EncodeToString(content),
		})
	}
	return data, nil
}

var capturePhone = regexp.MustCompile(`^\+?[0-9]{1,32}$`)

func CaptureSMSHandler(w http.ResponseWriter, r *http.Request) {
	if config.DemoMode {
		writeCaptureResponse(w, http.StatusForbidden, captureSMSResponse{Result: "error", Msg: "Capture is disabled in demo mode"})
		return
	}
	var request captureSMS
	if status := readCaptureRequest(w, r, 64<<10, &request); status != http.StatusOK {
		writeCaptureResponse(w, status, captureSMSResponse{Result: "error", Msg: "Invalid capture request"})
		return
	}
	recipients := strings.Split(request.Phone, ",")
	if len(recipients) > 100 || len(request.Message) > 16<<10 || strings.TrimSpace(request.Message) == "" {
		writeCaptureResponse(w, http.StatusBadRequest, captureSMSResponse{Result: "error", Msg: "Invalid message or recipient count"})
		return
	}
	for index, recipient := range recipients {
		recipients[index] = strings.TrimSpace(recipient)
		if !capturePhone.MatchString(recipients[index]) {
			writeCaptureResponse(w, http.StatusBadRequest, captureSMSResponse{Result: "error", Msg: "Invalid recipient number"})
			return
		}
	}
	ids, err := storage.StoreSMSBatch(request.Sender, recipients, request.Message, "")
	if err != nil {
		writeCaptureResponse(w, http.StatusInternalServerError, captureSMSResponse{Result: "error", Msg: "SMS could not be captured"})
		return
	}
	writeCaptureResponse(w, http.StatusOK, captureSMSResponse{Result: "success", Msg: "Accepted", IDs: ids})
}

func readCaptureRequest(w http.ResponseWriter, r *http.Request, limit int64, destination any) int {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	err := decoder.Decode(destination)
	if err == nil {
		err = decoder.Decode(new(any))
		if err == io.EOF {
			return http.StatusOK
		}
	}
	var sizeError *http.MaxBytesError
	if errors.As(err, &sizeError) {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadRequest
}

func writeCaptureResponse(w http.ResponseWriter, status int, response any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(response)
}
