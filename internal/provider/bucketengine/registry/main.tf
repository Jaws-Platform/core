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
variable "name" { type = string }
variable "binding" { type = string }
variable "data_role" { type = string }
variable "recovery_role" { type = string }
variable "prefix" { type = string }

provider "aws" {
  region              = var.region
  allowed_account_ids = [var.account]
  # Reconcile uncertain writes against the reservation before another attempt.
  max_retries = 1
  assume_role {
    role_arn     = var.provision_role
    session_name = var.session
  }
}

variable "reader_role" {
  type    = string
  default = ""
}

module "private_bucket" {
  source  = "registry.opentofu.org/jaws-platform/private-bucket/aws"
  version = "0.2.0"

  name           = var.name
  binding        = var.binding
  provision_role = var.provision_role
  recovery_role  = var.recovery_role
  data_role      = var.data_role
  reader_role    = var.reader_role
  prefix         = var.prefix
}

moved {
  from = aws_s3_bucket.private
  to   = module.private_bucket.aws_s3_bucket.private
}

moved {
  from = aws_s3_bucket_ownership_controls.private
  to   = module.private_bucket.aws_s3_bucket_ownership_controls.private
}

moved {
  from = aws_s3_bucket_policy.private
  to   = module.private_bucket.aws_s3_bucket_policy.private
}

moved {
  from = aws_s3_bucket_public_access_block.private
  to   = module.private_bucket.aws_s3_bucket_public_access_block.private
}

moved {
  from = aws_s3_bucket_server_side_encryption_configuration.private
  to   = module.private_bucket.aws_s3_bucket_server_side_encryption_configuration.private
}

moved {
  from = aws_s3_bucket_versioning.private
  to   = module.private_bucket.aws_s3_bucket_versioning.private
}
