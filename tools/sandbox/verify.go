package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// Exercise each published walkthrough using the normal operator API, then
// inspect the destination objects independently of the hub's own receipts.
func (ex example) verify(ctx context.Context, kube kubernetes.Interface, origin, operator, fixed string) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	endpoint := origin + "/api/v1/"
	post := func(route string, body data) (string, error) {
		payload, err := json.Marshal(body)
		if err != nil {
			return "", err
		}
		req, err := http.NewRequestWithContext(ctx, "POST", endpoint+route, bytes.NewReader(payload))
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+operator)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return "", err
		}
		defer func() { _ = res.Body.Close() }()
		var response struct {
			Release, ID string
			Targets     []struct{ ID string }
			Clusters    []string
		}
		if res.StatusCode != http.StatusOK || json.NewDecoder(res.Body).Decode(&response) != nil {
			return "", fmt.Errorf("%s rejected the walkthrough request with status %d", route, res.StatusCode)
		}
		if route == "plans" {
			var ids []string
			for _, t := range response.Targets {
				ids = append(ids, t.ID)
			}
			if response.ID == "" || !slices.Equal(ex.targets, ids) {
				return "", errors.New("unexpected sandbox review destinations")
			}
			return response.ID, nil
		}
		want := ex.targets
		if route == "clusters/dev-0/previews" {
			want = []string{"dev-0"}
		}
		if response.Release == "" || !slices.Equal(want, response.Clusters) {
			return "", errors.New("unexpected sandbox release destinations")
		}
		return response.Release, nil
	}
	await := func(release, code string, count int) error {
		var failure error
		err := wait(ctx, endpoint+"fleet", operator, func(b []byte) bool {
			var fleet struct {
				Jobs []struct {
					Release, Status string
					Result          struct {
						Code   string
						Report struct {
							PreviewOnly bool
							Changes     []struct{ Field, Kind string }
						}
					}
				}
			}
			if json.Unmarshal(b, &fleet) != nil {
				return false
			}
			n := 0
			for _, j := range fleet.Jobs {
				if j.Release != release || j.Status == "queued" || j.Status == "running" {
					continue
				}
				if j.Status != "succeeded" || j.Result.Code != code {
					failure = fmt.Errorf("expected %s, got %s", code, j.Result.Code)
					return true
				}
				report := j.Result.Report
				if code != "applied" && !report.PreviewOnly {
					failure = errors.New("expected sandbox upgrade to be disabled")
					return true
				}
				if code == "changes_found" && (len(report.Changes) != 1 || report.Changes[0].Field != "/data/SERVER_PORT" || report.Changes[0].Kind != "removed") {
					failure = errors.New("expected a removed SERVER_PORT")
					return true
				}
				n++
			}
			return n == count
		})
		return errors.Join(err, failure)
	}
	preview := func(code string) error {
		job, err := post("clusters/dev-0/previews", data{"candidate": "0.3.0"})
		if err != nil {
			return err
		}
		return await(job, code, 1)
	}
	check := func(message string) error {
		for _, id := range []string{"dev-0", "dev-1", "dev-2"} {
			obj, err := kube.CoreV1().ConfigMaps(id).Get(ctx, "tracking", meta.GetOptions{})
			if !slices.Contains(ex.targets, id) {
				if !apierrors.IsNotFound(err) {
					return fmt.Errorf("unexpected delivery to %s", id)
				}
				continue
			}
			if err != nil {
				return err
			}
			if obj.Data["message"] != message || obj.Data["SERVER_PORT"] != "8080" {
				return fmt.Errorf("unexpected effective configuration on %s", id)
			}
			if ex.path == "examples/shipping" {
				env := map[string]string{"dev-0": "lab", "dev-1": "lab-v2"}
				if obj.Data["environment"] != env[id] || obj.Data["project"] != "lab" || obj.Data["team"] != "shipping" || obj.Data["destination"] != id {
					return fmt.Errorf("incorrect project overlays on %s", id)
				}
			}
		}
		return nil
	}
	if err := check("Parcel ready for delivery"); err != nil {
		return err
	}
	if err := preview("changes_found"); err != nil {
		return err
	}
	id, err := post("plans", data{"application": "tracking", "selector": ex.selector, "revision": fixed})
	if err != nil {
		return err
	}
	release, err := post("plans/"+id+"/approve", data{})
	if err != nil {
		return err
	}
	if err = await(release, "applied", len(ex.targets)); err != nil {
		return err
	}
	if err = check("Parcel delivered"); err != nil {
		return err
	}
	if err = preview("unchanged"); err != nil {
		return err
	}
	fmt.Printf("Verified %s on %v. Caught removed SERVER_PORT, deployed the fix and verified a clean preview.\n", ex.filters, ex.targets)
	return nil
}
