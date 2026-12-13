package handlers

import (
	"net/http"
	"time"
)

// Flash messages are carried across a redirect in a short-lived cookie. The
// cookie holds only a key from this table, never free text, so it cannot be
// used to inject content into the page.
var flashMessages = map[string]string{
	"profile_saved":    "Your profile has been updated.",
	"password_changed": "Your password has been changed. Other sessions were signed out.",
	"welcome":          "Welcome to StudyMate! Your account is ready.",
	"logged_out":       "You have been logged out.",

	"document_uploaded":          "Your document was uploaded. Its text is being extracted in the background.",
	"document_retry":             "The document was queued for processing again.",
	"document_retry_unavailable": "Only documents whose processing failed can be retried.",
	"index_retry":                "The document was queued for search indexing again.",
	"index_retry_unavailable":    "Only documents whose search indexing failed can be retried.",
	"document_renamed":           "The document was renamed.",
	"document_deleted":           "The document was deleted.",
	"collection_created":         "The collection was created.",
	"collection_updated":         "The collection was updated.",
	"collection_deleted":         "The collection was deleted. Its documents were kept.",
	"collection_added":           "The document was added to the collection.",
	"collection_removed":         "The document was removed from the collection.",
}

const flashCookieName = "studymate_flash"

type flashCookie struct {
	secure bool
}

func (f flashCookie) set(w http.ResponseWriter, key string) {
	http.SetCookie(w, &http.Cookie{
		Name:     flashCookieName,
		Value:    key,
		Path:     "/",
		MaxAge:   60,
		HttpOnly: true,
		Secure:   f.secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// pop returns and clears the pending flash message, if any.
func (f flashCookie) pop(w http.ResponseWriter, r *http.Request) string {
	c, err := r.Cookie(flashCookieName)
	if err != nil {
		return ""
	}
	http.SetCookie(w, &http.Cookie{
		Name:     flashCookieName,
		Path:     "/",
		Expires:  time.Unix(0, 0),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   f.secure,
		SameSite: http.SameSiteLaxMode,
	})
	return flashMessages[c.Value]
}
