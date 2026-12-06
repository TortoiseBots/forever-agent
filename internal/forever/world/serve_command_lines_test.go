package world

// The bot and gm replies' lines (#365): a TBM: protocol line comes back as the server sent it, because Visible
// would eat "|r" and "|n" out of its fields ("TBM:ACTION_ACK|run start" became "TBM:ACTION_ACKun start"). Every
// other line keeps the display form, so a coloured system line is still stripped.

import (
	"testing"

	"github.com/pjerra/forever-agent/internal/forever/command"
)

// replyFromServer builds the reply the collector makes for these server lines: Raw is the display form and
// RawText the exact server text, index for index.
func replyFromServer(serverLines ...string) *command.Reply {
	rep := &command.Reply{Complete: true}
	for _, s := range serverLines {
		rep.RawText = append(rep.RawText, s)
		rep.Raw = append(rep.Raw, command.Visible(s))
	}
	return rep
}

func TestServeCommandLinesKeepTBMProtocol(t *testing.T) {
	cases := []struct {
		name   string
		server []string
		want   []string
	}{
		{
			name:   "action ack with run start",
			server: []string{"TBM:ACTION_ACK|run start|party|3|deadmines"},
			want:   []string{"TBM:ACTION_ACK|run start|party|3|deadmines"},
		},
		{
			name:   "refusal fields starting with r and n",
			server: []string{"TBM:ACTION_ACK|x|refused|none|not-enough"},
			want:   []string{"TBM:ACTION_ACK|x|refused|none|not-enough"},
		},
		{
			name:   "coloured non-TBM line is still stripped",
			server: []string{"|cff00ff00green|r plain"},
			want:   []string{"green plain"},
		},
		{
			name: "mixed reply keeps each line's own rule",
			server: []string{
				"TortoiseBots: run <tank>: deadmines running",
				"TBM:ACTION_ACK|run start|party|3|deadmines",
				"|cffffff00note|r here",
			},
			want: []string{
				"TortoiseBots: run <tank>: deadmines running",
				"TBM:ACTION_ACK|run start|party|3|deadmines",
				"note here",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := commandResult("bot run start", replyFromServer(tc.server...)).Lines
			if len(got) != len(tc.want) {
				t.Fatalf("Lines = %q, want %q", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("Lines[%d] = %q, want %q", i, got[i], tc.want[i])
				}
			}
		})
	}
}
