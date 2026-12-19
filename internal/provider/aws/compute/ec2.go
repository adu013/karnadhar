package compute

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/adu013/karnadhar/internal/engine"
	"github.com/adu013/karnadhar/internal/manifest"
	awsprovider "github.com/adu013/karnadhar/internal/provider/aws"
	networking "github.com/adu013/karnadhar/internal/provider/aws/networking"
)

type EC2Reconciler struct {
	client *ec2.Client
}

func NewEC2Reconciler(cfg aws.Config) *EC2Reconciler {
	return &EC2Reconciler{
		client: ec2.NewFromConfig(cfg),
	}
}

func (r *EC2Reconciler) Kind() string { return "EC2Instance" }

func (r *EC2Reconciler) resolveSubnetID(ctx context.Context, res manifest.ResourceManifest) (string, error) {
	if id := strings.TrimSpace(res.GetString("subnetId", "")); id != "" {
		return id, nil
	}
	if name := strings.TrimSpace(res.GetString("subnetName", "")); name != "" {
		subnet, err := networking.FindSubnetByName(ctx, r.client, name)
		if err != nil {
			return "", fmt.Errorf("lookup Subnet %q: %q", name, err)
		}
		if subnet == nil {
			return "", fmt.Errorf("EC2Instance %q: parent Subnet %q not found", res.Name, name)
		}
		return aws.ToString(subnet.SubnetId), nil
	}
	return "", fmt.Errorf("EC2Instance %q: spec.subnetId (or spec.subnetName) is required", res.Name)
}

// FindInstanceByName looks up a non-terminated Karnadhar-managed EC2 instance by Name tag.
func FindInstanceByName(ctx context.Context, client *ec2.Client, name string) (*types.Instance, error) {
	filters := append(
		awsprovider.NameFilters(name),
		types.Filter{
			Name:   aws.String("instance-state-name"),
			Values: []string{"pending", "running", "stopping", "stopped"},
		},
	)
	out, err := client.DescribeInstances(ctx, &ec2.DescribeInstancesInput{
		Filters: filters,
	})
	if err != nil {
		return nil, err
	}
	for _, res := range out.Reservations {
		for i := range res.Instances {
			return &res.Instances[i], nil
		}
	}
	return nil, nil
}

func (r *EC2Reconciler) Plan(ctx context.Context, res manifest.ResourceManifest) (engine.Diff, error) {
	wantImage := strings.TrimSpace(res.GetString("imageId", ""))
	if wantImage == "" {
		return engine.Diff{}, fmt.Errorf("EC2Instance %q: spec.imageId is required", res.Name)
	}
	wantType := strings.TrimSpace(res.GetString("instanceType", "t3.micro"))
	wantSubnet := strings.TrimSpace(res.GetString("subnetId", ""))
	if wantSubnet == "" {
		return engine.Diff{}, fmt.Errorf("EC2Instance %q: spec.subnetId is required", res.Name)
	}

	live, err := FindInstanceByName(ctx, r.client, res.Name)
	if err != nil {
		return engine.Diff{}, err
	}
	if live == nil {
		return engine.Diff{
			Action: engine.ActionCreate,
			Summary: fmt.Sprintf(
				"Create EC2Instance %q (ami=%s, type=%s, subnet=%s)",
				res.Name, wantImage, wantType, wantSubnet,
			),
		}, nil
	}

	if aws.ToString(live.ImageId) != wantImage {
		return engine.Diff{}, fmt.Errorf(
			"EC2Instance %q: imageId is immutable (%s -> %s)",
			res.Name, aws.ToString(live.ImageId), wantImage,
		)
	}
	if !strings.HasPrefix(wantSubnet, "${") && aws.ToString(live.SubnetId) != wantSubnet {
		return engine.Diff{}, fmt.Errorf(
			"EC2Instance %q: subnetId is immutable (%s -> %s)",
			res.Name, aws.ToString(live.SubnetId), wantSubnet,
		)
	}

	instanceID := aws.ToString(live.InstanceId)
	gotType := string(live.InstanceType)
	if gotType != wantType {
		return engine.Diff{
			Action: engine.ActionUpdate,
			Summary: fmt.Sprintf(
				"Update EC2Instance %q (%s) instanceType (%s -> %s)",
				res.Name, instanceID, gotType, wantType,
			),
		}, nil
	}

	return engine.Diff{
		Action:  engine.ActionNoop,
		Summary: fmt.Sprintf("EC2Instance %q: (%s) is up to date", res.Name, instanceID),
	}, nil
}

func (r *EC2Reconciler) Apply(ctx context.Context, res manifest.ResourceManifest) (map[string]string, error) {
	wantImage := strings.TrimSpace(res.GetString("imageId", ""))
	if wantImage == "" {
		return nil, fmt.Errorf("EC2Instance %q: spec.imageId is required", res.Name)
	}
	wantType := strings.TrimSpace(res.GetString("instanceType", "t3.micro"))
	wantSubnet := strings.TrimSpace(res.GetString("subnetId", ""))
	if wantSubnet == "" {
		return nil, fmt.Errorf("EC2Instance %q: spec.subnetId is required", res.Name)
	}
	wantKeyName := strings.TrimSpace(res.GetString("keyName", ""))
	wantUserData := res.GetString("userData", "")

	live, err := FindInstanceByName(ctx, r.client, res.Name)
	if err != nil {
		return nil, err
	}

	if live == nil {
		input := &ec2.RunInstancesInput{
			ImageId:      aws.String(wantImage),
			InstanceType: types.InstanceType(wantType),
			SubnetId:     aws.String(wantSubnet),
			MinCount:     aws.Int32(1),
			MaxCount:     aws.Int32(1),
			TagSpecifications: []types.TagSpecification{
				{
					ResourceType: types.ResourceTypeInstance,
					Tags:         awsprovider.KarnadharTags(res.Name),
				},
			},
		}
		if wantKeyName != "" {
			input.KeyName = aws.String(wantKeyName)
		}
		if wantUserData != "" {
			encoded := base64.StdEncoding.EncodeToString([]byte(wantUserData))
			input.UserData = aws.String(encoded)
		}
		if csv := strings.TrimSpace(res.GetString("securityGroupIdsCsv", "")); csv != "" {
			for _, part := range strings.Split(csv, ",") {
				if sgID := strings.TrimSpace(part); sgID != "" {
					input.SecurityGroupIds = append(input.SecurityGroupIds, sgID)
				}
			}
		}

		out, err := r.client.RunInstances(ctx, input)
		if err != nil {
			return nil, fmt.Errorf("run instance %s: %w", res.Name, err)
		}
		if len(out.Instances) == 0 {
			return nil, fmt.Errorf("run instance %s: no instance returned", res.Name)
		}
		live = &out.Instances[0]

		waiter := ec2.NewInstanceRunningWaiter(r.client)
		if err := waiter.Wait(ctx, &ec2.DescribeInstancesInput{
			InstanceIds: []string{aws.ToString(live.InstanceId)},
		}, 5*time.Minute); err != nil {
			return nil, fmt.Errorf("wait fot instance %s running: %w", aws.ToString(live.InstanceId), err)
		}
		// Re-fetch to capture assigned puclic/private IP addresses
		if refreshed, err := FindInstanceByName(ctx, r.client, res.Name); err == nil && refreshed != nil {
			live = refreshed
		}
	} else {
		if aws.ToString(live.ImageId) != wantImage {
			return nil, fmt.Errorf(
				"EC2Instance %q: imageId is immutable (%s -> %s)",
				res.Name, aws.ToString(live.ImageId), wantImage,
			)
		}
		if aws.ToString(live.SubnetId) != wantSubnet {
			return nil, fmt.Errorf(
				"EC2Instance %q: subnetId is immutable (%s -> %s)",
				res.Name, aws.ToString(live.SubnetId), wantSubnet,
			)
		}

		if string(live.InstanceType) != wantType {
			instanceID := aws.ToString(live.InstanceId)
			if live.State != nil && live.State.Name != types.InstanceStateNameStopped {
				if _, err := r.client.StopInstances(ctx, &ec2.StopInstancesInput{
					InstanceIds: []string{instanceID},
				}); err != nil {
					return nil, fmt.Errorf("stop instance %s for resize: %w", instanceID, err)
				}
				stopWaiter := ec2.NewInstanceStoppedWaiter(r.client)
				if err := stopWaiter.Wait(ctx, &ec2.DescribeInstancesInput{
					InstanceIds: []string{instanceID},
				}, 5*time.Minute); err != nil {
					return nil, fmt.Errorf("wait for instance %s stopped; %w", instanceID, err)
				}
			}

			if _, err := r.client.ModifyInstanceAttribute(ctx, &ec2.ModifyInstanceAttributeInput{
				InstanceId: aws.String(instanceID),
				InstanceType: &types.AttributeValue{
					Value: aws.String(wantType),
				},
			}); err != nil {
				return nil, fmt.Errorf("modify instance %s type: %w", instanceID, err)
			}

			if _, err := r.client.StartInstances(ctx, &ec2.StartInstancesInput{
				InstanceIds: []string{instanceID},
			}); err != nil {
				return nil, fmt.Errorf("start instance %s after resize: %w", instanceID, err)
			}
			runWaiter := ec2.NewInstanceRunningWaiter(r.client)
			if err := runWaiter.Wait(ctx, &ec2.DescribeInstancesInput{
				InstanceIds: []string{instanceID},
			}, 5*time.Minute); err != nil {
				return nil, fmt.Errorf("wait for instance %s running: %w", instanceID, err)
			}
		}
	}

	return map[string]string{
		"id":        aws.ToString(live.InstanceId),
		"privateIp": aws.ToString(live.PrivateIpAddress),
		"publicIp":  aws.ToString(live.PublicIpAddress),
	}, nil
}

func (r *EC2Reconciler) Destroy(ctx context.Context, res manifest.ResourceManifest) error {
	live, err := FindInstanceByName(ctx, r.client, res.Name)
	if err != nil || live == nil {
		return err
	}

	instanceID := aws.ToString(live.InstanceId)
	if _, err := r.client.TerminateInstances(ctx, &ec2.TerminateInstancesInput{
		InstanceIds: []string{instanceID},
	}); err != nil {
		return fmt.Errorf("terminate instance %s: %w", instanceID, err)
	}

	// Wait for termination so dependent Subnet/VPC teardown succeeds cleanly
	waiter := ec2.NewInstanceTerminatedWaiter(r.client)
	if err := waiter.Wait(ctx, &ec2.DescribeInstancesInput{
		InstanceIds: []string{instanceID},
	}, 5*time.Minute); err != nil {
		return fmt.Errorf("wait for instance %s terminated: %w", instanceID, err)
	}
	return nil
}
