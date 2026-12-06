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
variable "adopted_tags" { type = map(string) }
variable "adopted_policy" { type = string }

provider "aws" {
  region              = var.region
  allowed_account_ids = [var.account]
  # Reconcile uncertain writes against the reservation before another attempt.
  max_retries = 1
  default_tags { tags = var.adopted_tags }
  assume_role {
    role_arn     = var.provision_role
    session_name = var.session
  }
}

resource "aws_s3_bucket" "private" {
  bucket        = var.name
  force_destroy = false
  lifecycle {
    prevent_destroy = true
  }
}

resource "aws_s3_bucket_ownership_controls" "private" {
  bucket = aws_s3_bucket.private.id
  rule {
    object_ownership = "BucketOwnerEnforced"
  }
}

resource "aws_s3_bucket_public_access_block" "private" {
  bucket                  = aws_s3_bucket.private.id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_versioning" "private" {
  bucket = aws_s3_bucket.private.id
  versioning_configuration {
    status = "Enabled"
  }
}

resource "aws_s3_bucket_server_side_encryption_configuration" "private" {
  bucket = aws_s3_bucket.private.id
  rule {
    apply_server_side_encryption_by_default {
      sse_algorithm = "AES256"
    }
  }
}

# Data access is installed after the private controls and versioning are in place.
resource "aws_s3_bucket_policy" "private" {
  bucket = aws_s3_bucket.private.id
  policy = var.adopted_policy
  depends_on = [
    aws_s3_bucket_ownership_controls.private,
    aws_s3_bucket_public_access_block.private,
    aws_s3_bucket_versioning.private,
    aws_s3_bucket_server_side_encryption_configuration.private,
  ]
}
