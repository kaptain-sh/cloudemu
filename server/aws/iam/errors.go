package iam

import (
	"encoding/xml"
	"io"
	"net/http"

	cerrors "github.com/stackshy/cloudemu/v2/errors"
	"github.com/stackshy/cloudemu/v2/server/wire/awsquery"
)

// IAM uses the AWS Query ErrorResponse envelope. The Rust SDK checks the
// root element before decoding a service error such as NoSuchEntity.
type errorResponse struct {
	XMLName   xml.Name `xml:"ErrorResponse"`
	Xmlns     string   `xml:"xmlns,attr"`
	Type      string   `xml:"Error>Type"`
	Code      string   `xml:"Error>Code"`
	Message   string   `xml:"Error>Message"`
	RequestID string   `xml:"RequestId"`
}

func writeErr(w http.ResponseWriter, err error) {
	body := errorResponse{
		Xmlns:     Namespace,
		Type:      "Sender",
		Message:   cerrors.Message(err),
		RequestID: awsquery.RequestID,
	}

	var status int

	switch {
	case cerrors.IsNotFound(err):
		status, body.Code = http.StatusNotFound, "NoSuchEntity"
	case cerrors.IsAlreadyExists(err):
		status, body.Code = http.StatusConflict, "EntityAlreadyExists"
	case cerrors.IsInvalidArgument(err):
		status, body.Code = http.StatusBadRequest, "InvalidInput"
	case cerrors.IsFailedPrecondition(err):
		status, body.Code = http.StatusConflict, "DeleteConflict"
	case cerrors.GetCode(err) == cerrors.ResourceExhausted:
		status, body.Code = http.StatusConflict, "LimitExceeded"
	default:
		status, body.Code = http.StatusInternalServerError, "InternalFailure"
		body.Type = "Receiver"
	}

	w.Header().Set("Content-Type", "text/xml")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, xml.Header)
	_ = xml.NewEncoder(w).Encode(body)
}
