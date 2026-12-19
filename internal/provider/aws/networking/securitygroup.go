package networking

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
	awsprovider "github.com/adu013/karnadhar/internal/provider/aws"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

type SecurityGroupReconciler struct {
	client *ec2.Client
}

func NewSecurityGroupReconciler(cfg aws.Config) *SecurityGroupReconciler {
	return &SecurityGroupReconciler{
		client: ec2.NewFromConfig(cfg),
	}
}

func (r *SecurityGroupReconciler) Kind() string { return "SecurityGroup" }

func FindSecurityGroupByName(ctx context.Context, client *ec2.Client, name string) (*types.SecurityGroup, error) {
	out, err := client.DescribeSecurityGroups(ctx, &ec2.DescribeSecurityGroupsInput{
		Filters: awsprovider.NameFilters(name),
	})
	if err != nil {
		return nil, err
	}
	if len(out.SecurityGroups) == 0 {
		return nil, nil
	}
	return &out.SecurityGroups[0], nil
}

type sgRule struct {
	Protocol string
	FromPort int32
	ToPort   int32
	CidrIp   string
}

func parseIngressRules(res manifest.ResourceManifest) ([]sgRule, error) {
	var rules []sgRule

	// Structured YAML list: ingress:[{protocol, fromPort, toPort, cidrId}]
	if raw, ok := res.Spec["ingress"]; ok && raw != nil {
		items, ok := raw.([]any)
		if !ok {
			return nil, fmt.Errorf("SecurityGroup %q: spec.ingress must be a list", res.Name)
		}
		for _, item := range items {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			proto := strings.TrimSpace(fmt.Sprintf("%v", m["protocol"]))
			if proto == "" || proto == "<nil>" {
				proto = "tcp"
			}
			fromPort, err := strconv.Atoi(fmt.Sprintf("%v", m["fromPort"]))
			if err != nil {
				return nil, fmt.Errorf("SecurityGroup %q: invalid fromPort %v", res.Name, m["fromPort"])
			}
			toPort := fromPort
			if tp, exists := m["toPort"]; exists && tp != nil {
				toPort, err = strconv.Atoi(fmt.Sprintf("%v", tp))
				if err != nil {
					return nil, fmt.Errorf("SecurityGroup %q: invalid toPort %v", res.Name, tp)
				}
			}
			cidr := strings.TrimSpace(fmt.Sprintf("%v", m["cidrIp"]))
			if cidr == "" || cidr == "<nil>" {
				cidr = "0.0.0.0/0"
			}
			rules = append(rules, sgRule{
				Protocol: proto,
				FromPort: int32(fromPort),
				ToPort:   int32(toPort),
				CidrIp:   cidr,
			})
		}
	}

	// Optional compact CSV shorthand: ingressRules: "tcp:22:0.0.0.0/0, tcp:80:0.0.0.0/0"
	if csv := strings.TrimSpace(res.GetString("ingressRules", "")); csv != "" {
		for _, entry := range strings.Split(csv, ",") {
			parts := strings.Split(strings.TrimSpace(entry), ":")
			if len(parts) != 3 {
				return nil, fmt.Errorf(
					"SecurityGroup %q: invalid ingressRules entry %q (expected protocol:port:cidr)", res.Name,
				)
			}
			port, err := strconv.Atoi(strings.TrimSpace(parts[1]))
			if err != nil {
				return nil, fmt.Errorf("SecurityGroup %q: invalid port in %q", res.Name, entry)
			}
			rules = append(rules, sgRule{
				Protocol: strings.TrimSpace(parts[0]),
				FromPort: int32(port),
				ToPort:   int32(port),
				CidrIp:   strings.TrimSpace(parts[2]),
			})
		}
	}
	return rules, nil
}

func ruleKey(proto string, from, to int32, cidr string) string {
	return fmt.Sprintf("%s:%d-%d:%s", proto, from, to, cidr)
}

func liveIngress(sg *types.SecurityGroup) map[string]bool {
	set := make(map[string]bool)
	for _, perm := range sg.IpPermissions {
		proto := aws.ToString(perm.IpProtocol)
		from := aws.ToInt32(perm.FromPort)
		to := aws.ToInt32(perm.ToPort)
		for _, r := range perm.IpRanges {
			set[ruleKey(proto, from, to, aws.ToString(r.CidrIp))] = true
		}
	}
	return set
}

func (r *SecurityGroupReconciler) Plan(ctx context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	wantVPC := strings.TrimSpace(res.GetString("vpcId", ""))
	if wantVPC == "" {
		return engine.Diff{}, fmt.Errorf("SecurityGroup %g: spec.vpcId is required", res.Name)
	}
	wantRules, err := parseIngressRules(res)
	if err != nil {
		return engine.Diff{}, err
	}

	live, err := FindSecurityGroupByName(ctx, r.client, res.Name)
	if live == nil {
		return engine.Diff{
			Action: engine.ActionCreate,
			Summary: fmt.Sprintf(
				"Create SecurityGroup %q (vpc=%s, ingressRules=%d)",
				res.Name, wantVPC, len(wantRules),
			),
		}, nil
	}

	if !strings.HasPrefix(wantVPC, "${") && aws.ToString(live.VpcId) != wantVPC {
		return engine.Diff{}, fmt.Errorf(
			"SecurityGroup %q: vpcId is immutable (%s -> %s)",
			res.Name, aws.ToString(live.VpcId), wantVPC,
		)
	}

	sgID := aws.ToString(live.GroupId)
	gotSet := liveIngress(live)
	wantSet := make(map[string]bool, len(wantRules))
	for _, wr := range wantRules {
		wantSet[ruleKey(wr.Protocol, wr.FromPort, wr.ToPort, wr.CidrIp)] = true
	}

	if len(gotSet) != len(wantSet) {
		return engine.Diff{
			Action:  engine.ActionUpdate,
			Summary: fmt.Sprintf("Update SecurityGroup %q (%s) ingress rules", res.Name, sgID),
		}, nil
	}

	if len(gotSet) != len(wantSet) {
		return engine.Diff{
			Action:  engine.ActionUpdate,
			Summary: fmt.Sprintf("Update SecurityGroup %q (%s) ingress rules", res.Name, sgID),
		}, nil
	}
	for k := range wantSet {
		if !gotSet[k] {
			return engine.Diff{
				Action:  engine.ActionUpdate,
				Summary: fmt.Sprintf("Update SecurityGroup %q (%s) ingress rules", res.Name, sgID),
			}, nil
		}
	}

	return engine.Diff{
		Action:  engine.ActionNoop,
		Summary: fmt.Sprintf("SecurityGroup %q (%s) is up to date", res.Name, sgID),
	}, nil
}

func (r *SecurityGroupReconciler) Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	wantVPC := strings.TrimSpace(res.GetString("vpcId", ""))
	if wantVPC == "" {
		return nil, fmt.Errorf("SecurityGroup %q: spec.vpcId is required", res.Name)
	}
	desc := strings.TrimSpace(res.GetString("description", "Managed by Karnadhar"))
	wantRules, err := parseIngressRules(res)
	if err != nil {
		return nil, err
	}

	live, err := FindSecurityGroupByName(ctx, r.client, res.Name)
	if err != nil {
		return nil, err
	}

	if live == nil {
		out, err := r.client.CreateSecurityGroup(ctx, &ec2.CreateSecurityGroupInput{
			GroupName:   aws.String(res.Name),
			Description: aws.String(desc),
			VpcId:       aws.String(wantVPC),
			TagSpecifications: []types.TagSpecification{
				{
					ResourceType: types.ResourceTypeSecurityGroup,
					Tags:         awsprovider.KarnadharTags(res.Name),
				},
			},
		})
		if err != nil {
			return nil, fmt.Errorf("create security group %s: %w", res.Name, err)
		}
		live, err = FindSecurityGroupByName(ctx, r.client, res.Name)
		if err != nil || live == nil {
			return map[string]string{
				"id":    aws.ToString(out.GroupId),
				"vpcId": wantVPC,
			}, err
		}
	} else if aws.ToString(live.VpcId) != wantVPC {
		return nil, fmt.Errorf(
			"SecurityGroup %q: vpcId is immutable (%s -> %s)",
			res.Name, aws.ToString(live.VpcId), wantVPC,
		)
	}

	sgID := aws.ToString(live.GroupId)
	gotSet := liveIngress(live)
	wantSet := make(map[string]sgRule, len(wantRules))
	for _, wr := range wantRules {
		wantSet[ruleKey(wr.Protocol, wr.FromPort, wr.ToPort, wr.CidrIp)] = wr
	}

	// Revoke stale ingress rules
	var toRevoke []types.IpPermission
	for _, perm := range live.IpPermissions {
		proto := aws.ToString(perm.IpProtocol)
		from := aws.ToInt32(perm.FromPort)
		to := aws.ToInt32(perm.ToPort)
		for _, ipRange := range perm.IpRanges {
			cidr := aws.ToString(ipRange.CidrIp)
			if _, keep := wantSet[ruleKey(proto, from, to, cidr)]; !keep {
				toRevoke = append(toRevoke, types.IpPermission{
					IpProtocol: aws.String(proto),
					FromPort:   aws.Int32(from),
					ToPort:     aws.Int32(to),
					IpRanges:   []types.IpRange{{CidrIp: aws.String(cidr)}},
				})
			}
		}
	}
	if len(toRevoke) > 0 {
		if _, err := r.client.RevokeSecurityGroupIngress(ctx, &ec2.RevokeSecurityGroupIngressInput{
			GroupId:       live.GroupId,
			IpPermissions: toRevoke,
		}); err != nil {
			return nil, fmt.Errorf("revoke stale ingress on %s: %w", sgID, err)
		}
	}

	// Authorize missing ingress rules
	var toAuthorize []types.IpPermission
	for k, wr := range wantSet {
		if !gotSet[k] {
			toAuthorize = append(toAuthorize, types.IpPermission{
				IpProtocol: aws.String(wr.Protocol),
				FromPort:   aws.Int32(wr.FromPort),
				ToPort:     aws.Int32(wr.ToPort),
				IpRanges:   []types.IpRange{{CidrIp: aws.String(wr.CidrIp)}},
			})
		}
	}
	if len(toAuthorize) > 0 {
		if _, err := r.client.AuthorizeSecurityGroupIngress(ctx, &ec2.AuthorizeSecurityGroupIngressInput{
			GroupId:       live.GroupId,
			IpPermissions: toAuthorize,
		}); err != nil {
			return nil, fmt.Errorf("authorize ingress on %s: %w", sgID, err)
		}
	}

	return map[string]string{
		"id":    sgID,
		"vpcId": wantVPC,
	}, nil
}

func (r *SecurityGroupReconciler) Destroy(ctx context.Context, res manifest.ResourceManifest) error {
	live, err := FindSecurityGroupByName(ctx, r.client, res.Name)
	if err != nil || live == nil {
		return err
	}
	_, err = r.client.DeleteSecurityGroup(ctx, &ec2.DeleteSecurityGroupInput{
		GroupId: live.GroupId,
	})
	return err
}
