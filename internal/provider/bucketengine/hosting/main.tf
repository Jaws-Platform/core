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
variable "dns_role" { type = string }
variable "dns_account" { type = string }
variable "session" { type = string }
variable "name" { type = string }
variable "binding" { type = string }
variable "publisher_role" { type = string }
variable "standalone_role" {
  type    = string
  default = ""
}
variable "standalone_prefix" {
  type    = string
  default = ""
}
variable "recovery_role" { type = string }
variable "prefix" { type = string }
variable "hostname" { type = string }
variable "zone_id" { type = string }
variable "certificate" { type = string }
variable "error_page" { type = string }
variable "ownership_bucket" { type = string }
variable "ownership_key" { type = string }
variable "publish_ready" { type = bool }
variable "adopting" { type = bool }
variable "bucket_tags" { type = map(string) }
variable "distribution_tags" { type = map(string) }
variable "oac_name" { type = string }
variable "function_name" { type = string }

provider "aws" {
  region              = var.region
  allowed_account_ids = [var.account]
  max_retries         = 1
  assume_role {
    role_arn     = var.provision_role
    session_name = var.session
  }
}

provider "aws" {
  alias               = "dns"
  region              = "us-east-1"
  allowed_account_ids = [var.dns_account]
  max_retries         = 1
  assume_role {
    role_arn     = var.dns_role
    session_name = var.session
  }
}

locals {
  origin_id          = "s3-${var.name}"
  object_arn         = "${aws_s3_bucket.origin.arn}/${var.prefix}*"
  own_arn            = "arn:aws:s3:::${var.ownership_bucket}"
  own_key_arn        = "${local.own_arn}/${var.ownership_key}"
  list_actions       = ["s3:ListBucket"]
  read_actions       = ["s3:GetObject", "s3:GetObjectVersion"]
  publish_ops        = concat(local.read_actions, ["s3:PutObject", "s3:DeleteObject", "s3:GetObjectTagging", "s3:GetObjectVersionTagging", "s3:PutObjectTagging"])
  bucket_checks      = ["s3:GetBucketVersioning", "s3:GetBucketOwnershipControls", "s3:GetBucketObjectLockConfiguration"]
  private_roles      = concat([var.provision_role, var.recovery_role, var.publisher_role], var.standalone_role == "" ? [] : [var.standalone_role])
  standalone_actions = ["s3:GetObject", "s3:GetObjectVersion", "s3:PutObject"]

}

data "aws_route53_zone" "site" {
  provider     = aws.dns
  zone_id      = var.zone_id
  private_zone = false
}

resource "aws_s3_bucket" "origin" {
  bucket        = var.name
  force_destroy = false
  tags          = var.bucket_tags

  lifecycle {
    prevent_destroy = true
    precondition {
      condition     = !data.aws_route53_zone.site.private_zone && (var.hostname == trimsuffix(data.aws_route53_zone.site.name, ".") || endswith(var.hostname, ".${trimsuffix(data.aws_route53_zone.site.name, ".")}"))
      error_message = "Site requires the approved public parent hosted zone."
    }
  }
}

resource "aws_s3_bucket_ownership_controls" "origin" {
  bucket = aws_s3_bucket.origin.id
  rule {
    object_ownership = "BucketOwnerEnforced"
  }
}

resource "aws_s3_bucket_public_access_block" "origin" {
  bucket                  = aws_s3_bucket.origin.id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_versioning" "origin" {
  bucket = aws_s3_bucket.origin.id
  versioning_configuration {
    status = "Enabled"
  }
}

resource "aws_s3_bucket_server_side_encryption_configuration" "origin" {
  bucket = aws_s3_bucket.origin.id
  rule {
    apply_server_side_encryption_by_default {
      sse_algorithm = "AES256"
    }
  }
}

resource "aws_cloudfront_origin_access_control" "site" {
  name                              = var.oac_name
  origin_access_control_origin_type = "s3"
  signing_behavior                  = "always"
  signing_protocol                  = "sigv4"
  lifecycle { prevent_destroy = true }
}

resource "aws_cloudfront_function" "directories" {
  name    = var.function_name
  runtime = "cloudfront-js-2.0"
  publish = true
  code    = file("${path.module}/directories.js")
  lifecycle { prevent_destroy = true }
}

resource "aws_cloudfront_distribution" "site" {
  enabled             = true
  comment             = var.hostname
  aliases             = [var.hostname]
  default_root_object = "index.html"
  is_ipv6_enabled     = true
  http_version        = "http2and3"
  price_class         = "PriceClass_100"
  wait_for_deployment = true
  tags                = var.distribution_tags

  origin {
    origin_id                = local.origin_id
    domain_name              = aws_s3_bucket.origin.bucket_regional_domain_name
    origin_path              = var.prefix == "" ? "" : "/${trimsuffix(var.prefix, "/")}"
    origin_access_control_id = aws_cloudfront_origin_access_control.site.id
  }

  default_cache_behavior {
    target_origin_id           = local.origin_id
    viewer_protocol_policy     = "redirect-to-https"
    allowed_methods            = ["GET", "HEAD", "OPTIONS"]
    cached_methods             = ["GET", "HEAD"]
    compress                   = true
    cache_policy_id            = "658327ea-f89d-4fab-a63d-7e88639e58f6" # CachingOptimized
    response_headers_policy_id = "67f7725c-6f97-4210-82d7-5512b31e9d03" # SecurityHeadersPolicy
    function_association {
      event_type   = "viewer-request"
      function_arn = aws_cloudfront_function.directories.arn
    }
  }

  dynamic "custom_error_response" {
    for_each = var.error_page == "" ? [] : [403, 404]
    content {
      error_code            = custom_error_response.value
      error_caching_min_ttl = 60
      response_code         = 404
      response_page_path    = "/${var.error_page}"
    }
  }

  restrictions {
    geo_restriction {
      restriction_type = "none"
    }
  }

  viewer_certificate {
    acm_certificate_arn      = var.certificate
    ssl_support_method       = "sni-only"
    minimum_protocol_version = "TLSv1.2_2021"
  }

  # Establish private versioned storage before creating an edge route.
  depends_on = [
    aws_s3_bucket_ownership_controls.origin,
    aws_s3_bucket_public_access_block.origin,
    aws_s3_bucket_versioning.origin,
    aws_s3_bucket_server_side_encryption_configuration.origin,
  ]

  lifecycle { prevent_destroy = true }
}

resource "aws_s3_bucket_policy" "origin" {
  bucket = aws_s3_bucket.origin.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = concat([
      {
        Sid       = "CloudFrontOrigin"
        Effect    = "Allow"
        Principal = { Service = "cloudfront.amazonaws.com" }
        Action    = "s3:GetObject"
        Resource  = local.object_arn
        Condition = { StringEquals = { "AWS:SourceArn" = aws_cloudfront_distribution.site.arn } }
      },
      {
        Sid       = "RequireTLS"
        Effect    = "Deny"
        Principal = "*"
        Action    = "s3:*"
        Resource  = [aws_s3_bucket.origin.arn, "${aws_s3_bucket.origin.arn}/*"]
        Condition = { Bool = { "aws:SecureTransport" = "false", "aws:PrincipalIsAWSService" = "false" } }
      },
      {
        Sid       = "RestrictBucketPrincipals"
        Effect    = "Deny"
        Principal = "*"
        Action    = "s3:*"
        Resource  = [aws_s3_bucket.origin.arn, "${aws_s3_bucket.origin.arn}/*"]
        Condition = {
          ArnNotEquals    = { "aws:PrincipalArn" = local.private_roles }
          StringNotEquals = { "aws:PrincipalServiceName" = "cloudfront.amazonaws.com" }
        }
      },
      {
        Sid       = "RestrictPublisherActions"
        Effect    = "Deny"
        Principal = { AWS = var.publisher_role }
        NotAction = concat(local.publish_ops, local.list_actions, local.bucket_checks)
        Resource  = [aws_s3_bucket.origin.arn, "${aws_s3_bucket.origin.arn}/*"]
      },
      {
        Sid       = "RestrictPublisherListing"
        Effect    = "Deny"
        Principal = { AWS = var.publisher_role }
        Action    = local.list_actions
        Resource  = aws_s3_bucket.origin.arn
        Condition = { StringNotLike = { "s3:prefix" = concat(["${var.prefix}*"], var.ownership_bucket == var.name ? [var.ownership_key] : []) } }
      },
      {
        Sid       = "RecoveryList"
        Effect    = "Allow"
        Principal = { AWS = var.recovery_role }
        Action    = ["s3:ListBucket", "s3:ListBucketVersions"]
        Resource  = aws_s3_bucket.origin.arn
      },
      {
        Sid       = "RecoveryRead"
        Effect    = "Allow"
        Principal = { AWS = var.recovery_role }
        Action    = local.read_actions
        Resource  = "${aws_s3_bucket.origin.arn}/*"
      },
      ], var.prefix == "" ? [] : [
      {
        Sid         = "RestrictPublisherObjects"
        Effect      = "Deny"
        Principal   = { AWS = var.publisher_role }
        Action      = local.publish_ops
        NotResource = concat([local.object_arn], var.ownership_bucket == var.name ? [local.own_key_arn] : [])
      },
      ], var.ownership_bucket == var.name ? [
      {
        Sid       = "RetainPublishHistory"
        Effect    = "Deny"
        Principal = { AWS = var.publisher_role }
        Action    = "s3:DeleteObject"
        Resource  = local.own_key_arn
      },
      ] : [], [for statement in [
        {
          Sid       = "StandaloneObjects"
          Effect    = "Allow"
          Principal = { AWS = var.standalone_role }
          Action    = local.standalone_actions
          Resource  = "${aws_s3_bucket.origin.arn}/${var.standalone_prefix}*"
        },
        {
          Sid       = "StandaloneList"
          Effect    = "Allow"
          Principal = { AWS = var.standalone_role }
          Action    = local.list_actions
          Resource  = aws_s3_bucket.origin.arn
          Condition = { StringLike = { "s3:prefix" = "${var.standalone_prefix}*" } }
        },
        {
          Sid       = "RestrictStandaloneActions"
          Effect    = "Deny"
          Principal = { AWS = var.standalone_role }
          NotAction = concat(local.standalone_actions, local.list_actions)
          Resource  = [aws_s3_bucket.origin.arn, "${aws_s3_bucket.origin.arn}/*"]
        },
        {
          Sid         = "RestrictStandaloneObjects"
          Effect      = "Deny"
          Principal   = { AWS = var.standalone_role }
          Action      = local.standalone_actions
          NotResource = "${aws_s3_bucket.origin.arn}/${var.standalone_prefix}*"
        },
        {
          Sid       = "RestrictStandaloneList"
          Effect    = "Deny"
          Principal = { AWS = var.standalone_role }
          Action    = local.list_actions
          Resource  = aws_s3_bucket.origin.arn
          Condition = { StringNotLike = { "s3:prefix" = "${var.standalone_prefix}*" } }
        },
        {
          Sid       = "ReservePublicContentForPublisher"
          Effect    = "Deny"
          Principal = { AWS = var.standalone_role }
          Action    = "s3:PutObject"
          Resource  = local.object_arn
        },
        {
          Sid       = "PreserveDefaultEncryption"
          Effect    = "Deny"
          Principal = "*"
          Action    = "s3:PutObject"
          Resource  = "${aws_s3_bucket.origin.arn}/*"
          Condition = {
            Null            = { "s3:x-amz-server-side-encryption" = "false" }
            StringNotEquals = { "s3:x-amz-server-side-encryption" = "AES256" }
          }
        },
        {
          Sid       = "DenyCustomerKeys"
          Effect    = "Deny"
          Principal = "*"
          Action    = "s3:PutObject"
          Resource  = "${aws_s3_bucket.origin.arn}/*"
          Condition = { Null = { "s3:x-amz-server-side-encryption-customer-algorithm" = "false" } }
        },
    ] : statement if var.standalone_role != ""])
  })
  depends_on = [
    aws_s3_bucket_ownership_controls.origin,
    aws_s3_bucket_public_access_block.origin,
    aws_s3_bucket_versioning.origin,
    aws_s3_bucket_server_side_encryption_configuration.origin,
  ]
}

resource "aws_route53_record" "site" {
  for_each        = toset(["A", "AAAA"])
  provider        = aws.dns
  zone_id         = data.aws_route53_zone.site.zone_id
  name            = var.hostname
  type            = each.key
  allow_overwrite = false

  alias {
    name                   = aws_cloudfront_distribution.site.domain_name
    zone_id                = aws_cloudfront_distribution.site.hosted_zone_id
    evaluate_target_health = false
  }

  depends_on = [aws_s3_bucket_policy.origin]
  lifecycle { prevent_destroy = true }
}

resource "aws_iam_role_policy" "publisher" {
  count = var.publish_ready ? 1 : 0
  name  = var.adopting ? "jaws-public-site-publisher" : "jaws-site-${var.binding}"
  role  = element(reverse(split("/", var.publisher_role)), 0)
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect   = "Allow"
        Action   = local.publish_ops
        Resource = local.object_arn
      },
      {
        Effect    = "Allow"
        Action    = local.list_actions
        Resource  = aws_s3_bucket.origin.arn
        Condition = { StringLike = { "s3:prefix" = "${var.prefix}*" } }
      },
      {
        Effect   = "Allow"
        Action   = local.bucket_checks
        Resource = [aws_s3_bucket.origin.arn, local.own_arn]
      },
      {
        Effect    = "Allow"
        Action    = local.list_actions
        Resource  = local.own_arn
        Condition = { StringEquals = { "s3:prefix" = var.ownership_key } }
      },
      {
        Effect   = "Allow"
        Action   = ["s3:GetObject", "s3:PutObject"]
        Resource = local.own_key_arn
      },
      {
        Effect   = "Allow"
        Action   = ["cloudfront:GetDistribution", "cloudfront:CreateInvalidation", "cloudfront:GetInvalidation"]
        Resource = aws_cloudfront_distribution.site.arn
      },
    ]
  })
  depends_on = [aws_route53_record.site]
  lifecycle { prevent_destroy = true }
}
