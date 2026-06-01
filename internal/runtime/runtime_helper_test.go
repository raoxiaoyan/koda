package runtime

import (
	"errors"
	"testing"
)

func TestIsContainerNameConflict(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil error", err: nil, want: false},
		{
			name: "docker name conflict",
			err:  errors.New(`Error response from daemon: Conflict. The container name "/koda-b1-ee-3.9.1.0-runtime-init" is already in use by container "abc123". You have to remove (or rename) that container to be able to reuse that name.`),
			want: true,
		},
		{name: "unrelated error", err: errors.New("no such image"), want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isContainerNameConflict(tc.err); got != tc.want {
				t.Fatalf("isContainerNameConflict(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
