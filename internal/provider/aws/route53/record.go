package route53

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/route53/types"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
)

type RecordReconciler struct {
	client *route53.Client
}

func NewRecordReconciler(cfg aws.Config) *RecordReconciler {
	return &RecordReconciler{
		client: route53.NewFromConfig(cfg),
	}
}

func (r *RecordReconciler) Kind() string { return "Route53Record" }

func normalizeZoneID(id string) string {
	return strings.TrimPrefix(strings.TrimSpace(id), "/hostedzone/")
}

func normalizeDNSName(name string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
}

func getStringSlice(res manifest.ResourceManifest, key string) []string {
	v, ok := res.Spec[key]
	if !ok || v == nil {
		return nil
	}
	var out []string
	switch items := v.(type) {
	case string:
		for _, part := range strings.Split(items, ",") {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
	case []string:
		for _, s := range items {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				out = append(out, trimmed)
			}
		}
	case []any:
		for _, item := range items {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
	}
	sort.Strings(out)
	return out
}

func (r *RecordReconciler) findRecord(ctx context.Context, zoneID, recName, recType string) (*types.ResourceRecordSet, error) {
	fqdn := normalizeDNSName(recName) + "."
	out, err := r.client.ListResourceRecordSets(ctx, &route53.ListResourceRecordSetsInput{
		HostedZoneId:    aws.String(normalizeZoneID(zoneID)),
		StartRecordName: aws.String(fqdn),
		StartRecordType: types.RRType(recType),
		MaxItems:        aws.Int32(5),
	})
	if err != nil {
		return nil, err
	}
	for i := range out.ResourceRecordSets {
		rr := &out.ResourceRecordSets[i]
		if normalizeDNSName(aws.ToString(rr.Name)) == normalizeDNSName(recName) && string(rr.Type) == recType {
			return rr, nil
		}
	}
	return nil, nil
}

func (r *RecordReconciler) Plan(ctx context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	zoneID := normalizeZoneID(res.GetString("hostedZoneId", ""))
	if zoneID == "" {
		return engine.Diff{}, fmt.Errorf("Route53Record %q: spec.hostedZoneId is required", res.Name)
	}
	recName := normalizeDNSName(res.GetString("recordName", res.Name))
	recType := strings.ToUpper(strings.TrimSpace(res.GetString("type", "A")))
	ttl := int64(res.GetInt("ttl", 300))
	wantValues := getStringSlice(res, "values")
	aliasMap, hasAlias := res.Spec["aliasTarget"].(map[string]any)

	if !hasAlias && len(wantValues) == 0 {
		return engine.Diff{}, fmt.Errorf("Route53Record %q: either spec.values or spec.aliasTarget is required", res.Name)
	}

	live, err := r.findRecord(ctx, zoneID, recName, recType)
	if err != nil {
		return engine.Diff{}, fmt.Errorf("list route53 record %s: %w", recName, err)
	}
	if live == nil {
		return engine.Diff{
			Action:  engine.ActionCreate,
			Summary: fmt.Sprintf("Create Route53Record %q (%s %s)", res.Name, recType, recName),
		}, nil
	}

	drifted := false
	if hasAlias {
		wantDNS := normalizeDNSName(fmt.Sprintf("%v", aliasMap["dnsName"]))
		wantAliasZone := normalizeZoneID(fmt.Sprintf("%v", aliasMap["hostedZoneId"]))
		if live.AliasTarget == nil ||
			(!strings.HasPrefix(wantDNS, "${") && normalizeDNSName(aws.ToString(live.AliasTarget.DNSName)) != wantDNS) ||
			(!strings.HasPrefix(wantAliasZone, "${") && normalizeZoneID(aws.ToString(live.AliasTarget.HostedZoneId)) != wantAliasZone) {
			drifted = true
		}
	} else {
		var liveVals []string
		for _, rr := range live.ResourceRecords {
			liveVals = append(liveVals, aws.ToString(rr.Value))
		}
		sort.Strings(liveVals)
		if live.AliasTarget != nil || aws.ToInt64(live.TTL) != ttl || fmt.Sprint(liveVals) != fmt.Sprint(wantValues) {
			drifted = true
		}
	}

	if drifted {
		return engine.Diff{
			Action:  engine.ActionUpdate,
			Summary: fmt.Sprintf("Update Route53Record %q (%s %s)", res.Name, recType, recName),
		}, nil
	}

	return engine.Diff{
		Action:  engine.ActionNoop,
		Summary: fmt.Sprintf("Route53Record %q (%s %s) is up to date", res.Name, recType, recName),
	}, nil
}

func (r *RecordReconciler) Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	zoneID := normalizeZoneID(res.GetString("hostedZoneId", ""))
	if zoneID == "" {
		return nil, fmt.Errorf("Route53Record %q: spec.HostedZoneId is required", res.Name)
	}
	recName := normalizeDNSName(res.GetString("recordName", res.Name))
	recType := strings.ToUpper(strings.TrimSpace(res.GetString("type", "A")))
	ttl := int64(res.GetInt("ttl", 300))
	wantValues := getStringSlice(res, "values")
	aliasMap, hasAlias := res.Spec["aliasTarget"].(map[string]any)

	if !hasAlias && len(wantValues) == 0 {
		return nil, fmt.Errorf("Route53Record %q: either spec.values or spec.aliasTarget is required", res.Name)
	}

	rrSet := &types.ResourceRecordSet{
		Name: aws.String(recName + "."),
		Type: types.RRType(recType),
	}

	if hasAlias {
		dnsName := normalizeDNSName(fmt.Sprintf("%v", aliasMap["dnsName"]))
		aliasZone := normalizeZoneID(fmt.Sprintf("%v", aliasMap["hostedZoneId"]))
		if dnsName == "" || dnsName == "<nil>" || aliasZone == "" || aliasZone == "<nil>" {
			return nil, fmt.Errorf("Route53Record %q: aliasTarget.dnsName and aliasTarget.hostedZoneId are required", res.Name)
		}
		evalHealth := true
		if rawEval, ok := aliasMap["evaluateTargetHealth"]; ok {
			if b, ok := rawEval.(bool); ok {
				evalHealth = b
			}
		}
		rrSet.AliasTarget = &types.AliasTarget{
			DNSName:              aws.String(dnsName + "."),
			HostedZoneId:         aws.String(aliasZone),
			EvaluateTargetHealth: evalHealth,
		}
	} else {
		rrSet.TTL = aws.Int64(ttl)
		for _, v := range wantValues {
			rrSet.ResourceRecords = append(rrSet.ResourceRecords, types.ResourceRecord{
				Value: aws.String(v),
			})
		}
	}

	if _, err := r.client.ChangeResourceRecordSets(ctx, &route53.ChangeResourceRecordSetsInput{
		HostedZoneId: aws.String(zoneID),
		ChangeBatch: &types.ChangeBatch{
			Comment: aws.String(fmt.Sprintf("Managed by Karnadhar (%s)", res.Name)),
			Changes: []types.Change{
				{
					Action:            types.ChangeActionUpsert,
					ResourceRecordSet: rrSet,
				},
			},
		},
	}); err != nil {
		return nil, fmt.Errorf("upsert route53 record %s (%s): %w", recName, recType, err)
	}

	return map[string]string{
		"id":           fmt.Sprintf("%s/%s/%s", zoneID, recName, recType),
		"fqdn":         recName,
		"hostedZoneId": zoneID,
	}, nil
}

func (r *RecordReconciler) Destroy(ctx context.Context, res manifest.ResourceManifest) error {
	zoneID := normalizeZoneID(res.GetString("hostedZoneId", ""))
	if zoneID == "" {
		return nil
	}

	if strings.HasPrefix(zoneID, "${Route53HostedZone") {
		inner := strings.TrimSuffix(strings.TrimPrefix(zoneID, "${Route53HostedZone."), "}")
		parts := strings.Split(inner, ".")
		zoneResName := parts[0]

		hzList, err := r.client.ListHostedZones(ctx, &route53.ListHostedZonesInput{})
		if err != nil {
			return err
		}
		resolved := ""
		for _, hz := range hzList.HostedZones {
			id := normalizeZoneID(aws.ToString(hz.Id))
			if strings.TrimSuffix(aws.ToString(hz.Name), ".") == zoneResName {
				resolved = id
				break
			}
			tagsOut, err := r.client.ListTagsForResource(ctx, &route53.ListTagsForResourceInput{
				ResourceType: types.TagResourceTypeHostedzone,
				ResourceId:   aws.String(id),
			})
			if err == nil && tagsOut.ResourceTagSet != nil {
				for _, t := range tagsOut.ResourceTagSet.Tags {
					if aws.ToString(t.Key) == "karnadhar.dev/name" && aws.ToString(t.Value) == zoneResName {
						resolved = id
						break
					}
				}
			}
			if resolved != "" {
				break
			}
		}
		if resolved == "" {
			return nil
		}
		zoneID = resolved
	}

	recName := normalizeDNSName(res.GetString("recordName", res.Name))
	if recName == "" {
		return nil
	}
	recType := strings.ToUpper(strings.TrimSpace(res.GetString("type", "A")))

	live, err := r.findRecord(ctx, zoneID, recName, recType)
	if err != nil || live == nil {
		return err
	}

	_, err = r.client.ChangeResourceRecordSets(ctx, &route53.ChangeResourceRecordSetsInput{
		HostedZoneId: aws.String(zoneID),
		ChangeBatch: &types.ChangeBatch{
			Comment: aws.String(fmt.Sprintf("Deleted by karnadhar (%s)", res.Name)),
			Changes: []types.Change{
				{
					Action:            types.ChangeActionDelete,
					ResourceRecordSet: live,
				},
			},
		},
	})
	return err
}
