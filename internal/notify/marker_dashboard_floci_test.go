//go:build floci

package notify_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"

	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/test/awstest"
)

func TestDashboardSinkOnFloci(t *testing.T) {
	ctx := context.Background()
	world := awstest.New(t)
	account := world.Account(awstest.RandomAccountID())
	client := cloudwatch.NewFromConfig(account.AWSConfig("us-east-1"))
	name := "yd-markers-" + awstest.RandomSuffix()
	body := `{"widgets":[{"type":"metric","x":0,"y":0,"width":12,"height":6,"properties":{"view":"timeSeries","metrics":[["AWS/ECS","CPUUtilization"]]}}]}`
	if _, err := client.PutDashboard(ctx, &cloudwatch.PutDashboardInput{DashboardName: aws.String(name), DashboardBody: aws.String(body)}); err != nil {
		t.Fatalf("PutDashboard: %v", err)
	}
	t.Cleanup(func() {
		_, _ = client.DeleteDashboards(ctx, &cloudwatch.DeleteDashboardsInput{DashboardNames: []string{name}})
	})

	sink := notify.DashboardSink{Clients: func(context.Context, string) (notify.DashboardAPI, error) { return client, nil }}
	deploy := notify.Marker{Service: "api", Version: "1.4.2", RunID: 45, RunURL: "https://yd.example/runs/45", At: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)}
	restore := deploy
	restore.Restore, restore.RunID, restore.At = true, 46, deploy.At.Add(time.Hour)

	send := func(m notify.Marker) {
		t.Helper()
		row := notify.MarkerRow{Target: notify.MarkerTargetDashboard, Marker: m, Account: account.ID, Dashboard: name}
		if err := sink.Send(ctx, row); err != nil {
			t.Fatalf("Send(%s): %v", m.Title(), err)
		}
	}
	send(deploy)
	send(restore)

	out, err := client.GetDashboard(ctx, &cloudwatch.GetDashboardInput{DashboardName: aws.String(name)})
	if err != nil {
		t.Fatalf("GetDashboard: %v", err)
	}
	var doc struct {
		Widgets []struct {
			Properties struct {
				Annotations struct {
					Vertical []struct {
						Label string `json:"label"`
						Value string `json:"value"`
						Color string `json:"color"`
					} `json:"vertical"`
				} `json:"annotations"`
			} `json:"properties"`
		} `json:"widgets"`
	}
	if err := json.Unmarshal([]byte(aws.ToString(out.DashboardBody)), &doc); err != nil {
		t.Fatalf("dashboard body is not JSON: %v", err)
	}
	vertical := doc.Widgets[0].Properties.Annotations.Vertical
	if len(vertical) != 2 {
		t.Fatalf("vertical annotations = %d, want the deploy and the restore: %+v", len(vertical), vertical)
	}
	checks := []struct {
		marker notify.Marker
		color  string
	}{{deploy, "#2ca02c"}, {restore, "#ff7f0e"}}
	for i, c := range checks {
		want := "[yumdrake] " + c.marker.Title()
		if vertical[i].Label != want || vertical[i].Value != c.marker.At.UTC().Format(time.RFC3339) || vertical[i].Color != c.color {
			t.Errorf("annotation %d = %+v, want label %q at %s in %s", i, vertical[i], want, c.marker.At, c.color)
		}
		if !strings.Contains(vertical[i].Label, "run "+map[bool]string{true: "46", false: "45"}[c.marker.Restore]) {
			t.Errorf("annotation %d label %q names the wrong run", i, vertical[i].Label)
		}
	}
}
