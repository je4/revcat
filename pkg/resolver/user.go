package resolver

import (
	"slices"
	"time"
)

// NewGuestUser returns a default unauthenticated User belonging to global/guest
// with a 24-hour expiration window.
func NewGuestUser() *User {
	return &User{
		Id:        "0",
		Groups:    []string{"global/guest"},
		Email:     "",
		FirstName: "",
		LastName:  "Guest",
		HomeOrg:   "",
		Exp:       time.Now().Add(time.Hour * 24),
		LoggedIn:  false,
		LoggedOut: false,
	}
}

// User represents an authenticated or guest caller and their ACL group memberships.
type User struct {
	Id        string    `json:"Id"`
	Groups    []string  `json:"Groups"`
	Email     string    `json:"email"`
	FirstName string    `json:"firstName"`
	LastName  string    `json:"lastName"`
	HomeOrg   string    `json:"homeOrg"`
	Exp       time.Time `json:"exp"`
	LoggedIn  bool      `json:"loggedIn"`
	LoggedOut bool      `json:"loggedOut"`
}

func (u User) inGroup(grp string) bool {
	return slices.Contains(u.Groups, grp)
}
