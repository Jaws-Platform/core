terraform {
  required_version = "= 1.13.11"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "= 6.73.0"
    }
  }
  backend "s3" {
    encrypt             = true
    use_lockfile        = true
    allowed_account_ids = [var.tooling_account]
  }
}

provider "aws" {
  region              = var.region
  allowed_account_ids = [var.tooling_account]
}

data "aws_partition" "current" {}

data "aws_subnet" "selected" {
  for_each = var.subnet_ids
  id       = each.key
}

data "aws_security_group" "selected" {
  for_each = var.security_group_ids
  id       = each.key
}

locals {
  partition = data.aws_partition.current.partition
  beacon_private_ecr = try(regex(
    "^(?P<account>[0-9]{12})\\.dkr\\.ecr\\.(?P<region>[a-z0-9-]+)\\.amazonaws\\.com/(?P<repository>.+)$",
    split("@", var.beacon_image)[0],
  ), null)

  # Build the allowlist from exact installed names. Beacon gets neither wildcard
  # invocation nor permission to modify functions, roles or release evidence.
  worker_arns = { for project, worker in var.projects :
    project => "arn:${local.partition}:lambda:${var.region}:${var.tooling_account}:function:${worker.function_name}"
  }
  table_arn  = "arn:${local.partition}:dynamodb:${var.region}:${var.tooling_account}:table/${var.table_name}"
  role_names = concat([var.task_execution_role_name, var.beacon_role_name], [for p in var.projects : p.role_name])
  schedule_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect    = "Allow"
        Action    = "dynamodb:Query"
        Resource  = local.table_arn
        Condition = { "ForAllValues:StringEquals" = { "dynamodb:LeadingKeys" = keys(var.projects) }, Null = { "dynamodb:LeadingKeys" = "false" } }
      },
      { Effect = "Allow", Action = "lambda:InvokeFunction", Resource = values(local.worker_arns) }
    ]
  })
  task_trust = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Action    = "sts:AssumeRole"
      Principal = { Service = "ecs-tasks.amazonaws.com" }
      Condition = {
        StringEquals = { "aws:SourceAccount" = var.tooling_account }
        ArnLike      = { "aws:SourceArn" = "arn:${local.partition}:ecs:${var.region}:${var.tooling_account}:*" }
      }
    }]
  })
}

resource "aws_ecs_cluster" "tooling" {
  name = var.cluster_name
  lifecycle {
    precondition {
      condition     = length(distinct([for name in local.role_names : lower(name)])) == length(local.role_names)
      error_message = "Give the task execution role, Beacon and every worker distinct IAM role names."
    }
  }
}

# The project partition limits each worker to reading its own releases. This
# initial table has no secondary index; Beacon can query each enrolled project.
resource "aws_dynamodb_table" "releases" {
  name                        = var.table_name
  billing_mode                = "PAY_PER_REQUEST"
  hash_key                    = "project"
  range_key                   = "release_id"
  deletion_protection_enabled = true

  attribute {
    name = "project"
    type = "S"
  }
  attribute {
    name = "release_id"
    type = "S"
  }
  point_in_time_recovery { enabled = true }
  lifecycle { prevent_destroy = true }
}

resource "aws_iam_role" "task_execution" {
  name               = var.task_execution_role_name
  assume_role_policy = local.task_trust
}

moved {
  from = aws_iam_role_policy.image_pull
  to   = aws_iam_role_policy.image_pull[0]
}

resource "aws_iam_role_policy" "image_pull" {
  # Fargate pulls the public image anonymously.
  count = local.beacon_private_ecr == null ? 0 : 1
  role  = aws_iam_role.task_execution.id
  name  = "image-pull"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      { Effect = "Allow", Action = "ecr:GetAuthorizationToken", Resource = "*" },
      {
        Effect   = "Allow"
        Action   = ["ecr:BatchCheckLayerAvailability", "ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer"]
        Resource = "arn:${local.partition}:ecr:${local.beacon_private_ecr.region}:${local.beacon_private_ecr.account}:repository/${local.beacon_private_ecr.repository}"
      }
    ]
  })
}

resource "aws_iam_role" "beacon" {
  name               = var.beacon_role_name
  assume_role_policy = local.task_trust
}

resource "aws_iam_role_policy" "schedule" {
  role   = aws_iam_role.beacon.id
  name   = "schedule"
  policy = local.schedule_policy
  lifecycle {
    precondition {
      # Beacon's only inline policy contains all project keys and worker ARNs.
      # This also keeps their copy in its task definition below the ECS size limit.
      condition     = length(local.schedule_policy) <= 10240
      error_message = "The enrolled worker allowlist exceeds the IAM role's 10,240-character inline policy quota."
    }
  }
}

resource "aws_iam_role" "worker" {
  for_each = var.projects
  name     = each.value.role_name
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect = "Allow", Action = "sts:AssumeRole", Principal = { Service = "lambda.amazonaws.com" }
    }]
  })
}

resource "aws_iam_role_policy" "worker_state" {
  for_each = var.projects
  role     = aws_iam_role.worker[each.key].id
  name     = "read-project-state"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Action    = ["dynamodb:GetItem", "dynamodb:Query"]
      Resource  = local.table_arn
      Condition = { "ForAllValues:StringEquals" = { "dynamodb:LeadingKeys" = [each.key] }, Null = { "dynamodb:LeadingKeys" = "false" } }
    }]
  })
}

resource "aws_lambda_function" "worker" {
  for_each      = var.projects
  function_name = each.value.function_name
  package_type  = "Image"
  image_uri     = var.worker_image
  architectures = ["x86_64"]
  role          = aws_iam_role.worker[each.key].arn
  depends_on    = [aws_iam_role_policy.worker_state]
  environment {
    variables = { PROJECT = each.key, RELEASE_TABLE = aws_dynamodb_table.releases.name }
  }
  lifecycle {
    precondition {
      condition     = split(".", var.worker_image)[3] == var.region
      error_message = "The worker image must be in private ECR in the Lambda function's region."
    }
  }
}

resource "aws_ecs_task_definition" "beacon" {
  family                   = var.service_name
  network_mode             = "awsvpc"
  requires_compatibilities = ["FARGATE"]
  cpu                      = "256"
  memory                   = "512"
  execution_role_arn       = aws_iam_role.task_execution.arn
  task_role_arn            = aws_iam_role.beacon.arn
  runtime_platform {
    cpu_architecture        = "X86_64"
    operating_system_family = "LINUX"
  }
  container_definitions = jsonencode([{
    name      = "beacon"
    image     = var.beacon_image
    essential = true
    environment = [
      { name = "RELEASE_TABLE", value = aws_dynamodb_table.releases.name },
      { name = "PROJECT_WORKERS", value = jsonencode(local.worker_arns) }
    ]
  }])
}

resource "aws_ecs_service" "beacon" {
  name                  = var.service_name
  cluster               = aws_ecs_cluster.tooling.arn
  task_definition       = aws_ecs_task_definition.beacon.arn
  desired_count         = 1
  launch_type           = "FARGATE"
  wait_for_steady_state = true
  network_configuration {
    assign_public_ip = false
    subnets          = var.subnet_ids
    security_groups  = var.security_group_ids
  }
  lifecycle {
    precondition {
      condition = length(distinct(concat(
        [for subnet in data.aws_subnet.selected : subnet.vpc_id],
        [for group in data.aws_security_group.selected : group.vpc_id],
      ))) == 1
      error_message = "The selected subnets and security groups must belong to one VPC."
    }
  }
  depends_on = [aws_iam_role_policy.image_pull, aws_iam_role_policy.schedule, aws_lambda_function.worker]
}
