terraform {
  required_version = "= 1.13.11"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "= 6.73.0"
    }
  }
  backend "s3" {
    encrypt      = true
    use_lockfile = true
  }
}

variable "account" { type = string }
variable "region" { type = string }
variable "provision_role" { type = string }
variable "session" { type = string }
variable "binding" { type = string }
variable "name" { type = string }

variable "kind" {
  type = string
  validation {
    condition     = contains(["private", "public", "publisher"], var.kind)
    error_message = "Select a private repository, a public repository or a publisher."
  }
}

variable "keep_images" {
  type    = number
  default = 0
}
variable "subject" {
  type    = string
  default = ""
}
variable "private_repositories" {
  type    = list(string)
  default = []
}
variable "public_repositories" {
  type    = list(string)
  default = []
}

provider "aws" {
  region              = var.region
  allowed_account_ids = [var.account]
  max_retries         = 1
  assume_role {
    role_arn     = var.provision_role
    session_name = var.session
  }
}

locals {
  publisher = var.kind == "publisher" ? 1 : 0
  tags      = { JAWSBinding = var.binding }

  # Logging in takes no resource. Pushing is scoped to the named repositories.
  push = [for statement in [
    { Effect = "Allow", Action = ["ecr:GetAuthorizationToken"], Resource = ["*"], Targets = var.private_repositories },
    {
      Effect = "Allow"
      Action = [
        "ecr:BatchCheckLayerAvailability", "ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer",
        "ecr:InitiateLayerUpload", "ecr:UploadLayerPart", "ecr:CompleteLayerUpload", "ecr:PutImage",
      ]
      Resource = var.private_repositories, Targets = var.private_repositories
    },
    { Effect = "Allow", Action = ["ecr-public:GetAuthorizationToken", "sts:GetServiceBearerToken"], Resource = ["*"], Targets = var.public_repositories },
    {
      Effect = "Allow"
      Action = [
        "ecr-public:BatchCheckLayerAvailability", "ecr-public:InitiateLayerUpload",
        "ecr-public:UploadLayerPart", "ecr-public:CompleteLayerUpload", "ecr-public:PutImage",
      ]
      Resource = var.public_repositories, Targets = var.public_repositories
    },
  ] : { Effect = statement.Effect, Action = statement.Action, Resource = statement.Resource } if length(statement.Targets) > 0]
}

resource "aws_ecr_repository" "private" {
  count                = var.kind == "private" ? 1 : 0
  name                 = var.name
  image_tag_mutability = "IMMUTABLE"
  force_delete         = false
  tags                 = local.tags

  image_scanning_configuration {
    scan_on_push = true
  }
  encryption_configuration {
    encryption_type = "AES256"
  }
  lifecycle {
    prevent_destroy = true
  }
}

resource "aws_ecr_lifecycle_policy" "keep" {
  count      = var.kind == "private" && var.keep_images > 0 ? 1 : 0
  repository = aws_ecr_repository.private[0].name
  policy = jsonencode({
    rules = [{
      rulePriority = 1
      description  = "Keep the newest ${var.keep_images} images"
      selection    = { tagStatus = "any", countType = "imageCountMoreThan", countNumber = var.keep_images }
      action       = { type = "expire" }
    }]
  })
}

# ECR Public exists only in us-east-1 and has no lifecycle policies.
resource "aws_ecrpublic_repository" "public" {
  count           = var.kind == "public" ? 1 : 0
  repository_name = var.name
  force_destroy   = false
  tags            = local.tags

  lifecycle {
    prevent_destroy = true
    precondition {
      condition     = var.region == "us-east-1" && var.keep_images == 0
      error_message = "A public repository is created in us-east-1 and keeps every image."
    }
  }
}

data "aws_iam_openid_connect_provider" "github" {
  count = local.publisher
  url   = "https://token.actions.githubusercontent.com"
}

resource "aws_iam_role" "publisher" {
  count       = local.publisher
  name        = var.name
  description = "Pushes images for runs of ${var.subject}"
  tags        = local.tags

  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Action    = "sts:AssumeRoleWithWebIdentity"
      Principal = { Federated = data.aws_iam_openid_connect_provider.github[0].arn }
      Condition = {
        StringEquals = {
          "token.actions.githubusercontent.com:aud" = "sts.amazonaws.com"
          "token.actions.githubusercontent.com:sub" = var.subject
        }
      }
    }]
  })

  lifecycle {
    prevent_destroy = true
    precondition {
      condition     = can(regex("^repo:[^*?]+:environment:[^*?:]+$", var.subject)) && length(var.private_repositories) + length(var.public_repositories) > 0
      error_message = "A publisher trusts one repository in one GitHub environment and pushes to at least one repository."
    }
  }
}

resource "aws_iam_role_policy" "push" {
  count  = local.publisher
  name   = "push"
  role   = aws_iam_role.publisher[0].id
  policy = jsonencode({ Version = "2012-10-17", Statement = local.push })
}

output "arn" {
  value = one(concat(aws_ecr_repository.private[*].arn, aws_ecrpublic_repository.public[*].arn, aws_iam_role.publisher[*].arn))
}

output "uri" {
  value = one(concat(aws_ecr_repository.private[*].repository_url, aws_ecrpublic_repository.public[*].repository_uri, [for r in aws_iam_role.publisher : ""]))
}
