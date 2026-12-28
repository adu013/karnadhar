package scaffold

func renderAgentInstructions() string {
	return `# Karnadhar AI Agent Instruction

This project uses **Karnadhar** (declarative YAML Infrastructure-as-Code)

## Rules for Modifying Instructions
1. Define resource in *.kd.yaml files using flat top-level documents seperated by ---.
2. Reference outputs across resources using "${Kind.name.id}" (e.g., "${VPC.primary-vpc.id}")
3. Supported AWS Kinds: VPC, Subnet, InternetGateway, RouteTable, SecurityGroup, LoadBalancer, Listener, TargetGroup, Rooute53HostedZone, EC2Instance, ECSCluster, LambdaFunction, IAMRole, IAMPolicy, RDSInstance, S3Bucket, AmplifyApp.
4. Always set lifecycle.PreventDestroy: true on stateful Databases (RDSInstance) and critical storage (S3Bucket).
5. Safe deployment workflow:
   - Run ` + "`karnadhar plan`" + ` or ` + "`karnadhar makemigrations`" + ` first to preview changes.
   - Never run ` + "`karnadhar destroy`" + ` without explicit user confirmation.
`
}
