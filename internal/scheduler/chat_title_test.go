package scheduler

import "testing"

func TestCleanGeneratedChatTitle(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"标题：「今日待派发任务人选评估」。", "今日待派发任务人选评估"},
		{"《OONA 问卷枚举兼容改造》\n附带说明", "OONA 问卷枚举兼容改造"},
		{"\"历史缺陷归属与派单评估\"", "历史缺陷归属与派单评估"},
		{"  ", ""},
	}
	for _, tc := range cases {
		got := cleanGeneratedChatTitle(tc.in)
		if got != tc.want {
			t.Fatalf("cleanGeneratedChatTitle(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
