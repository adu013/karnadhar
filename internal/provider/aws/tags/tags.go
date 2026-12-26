package tags

import (
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

// KarnadharTags returns the standard tags applied to evry managed resources
func KarnadharTags(name string) []types.Tag {
	return []types.Tag{
		{Key: aws.String("Name"), Value: aws.String(name)},
		{Key: aws.String("ManagedBy"), Value: aws.String("Karnadhar")},
	}
}

// NameFilters returns filters to look up a Karnadhar-managed ressources by metadata.name
func NameFilters(name string) []types.Filter {
	return []types.Filter{
		{Name: aws.String("tag:Name"), Values: []string{name}},
		{Name: aws.String("tag:ManagedBy"), Values: []string{"Karnadhar"}},
	}
}
