package endpoints

import (
	"testing"

	"github.com/bytedance/sonic"
	"github.com/stretchr/testify/require"

	"github.com/0xB1a60/morodb/pkg/jqf"
)

func TestConvertTrace(t *testing.T) {
	t.Parallel()

	b, err := sonic.Marshal(convertTrace(jqf.Trace{
		Label: "AND",
		Children: []jqf.Trace{
			{Label: "Filter: a", Props: []string{"FAIL", "Actual: ...99\x1b[31m9\x1b[0ma...", "Actual: \xff"}},
		},
	}))
	require.NoError(t, err)
	require.JSONEq(t, `{"label":"AND","pass":false,"props":[],"children":[
		{"label":"Filter: a","pass":false,"props":["FAIL","Actual: ...999a...","Actual: \uFFFD"]}
	]}`, string(b))
}
