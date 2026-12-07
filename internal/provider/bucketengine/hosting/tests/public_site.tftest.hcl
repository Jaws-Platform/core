mock_provider "aws" {
  mock_resource "aws_s3_bucket" {
    defaults = {
      arn                         = "arn:aws:s3:::example-docs-web"
      bucket_regional_domain_name = "example-docs-web.s3.us-west-2.amazonaws.com"
    }
  }
  mock_resource "aws_cloudfront_function" {
    defaults = {
      arn = "arn:aws:cloudfront::333333333333:function/jaws-index-example"
    }
  }
  mock_resource "aws_cloudfront_distribution" {
    defaults = {
      arn            = "arn:aws:cloudfront::333333333333:distribution/E123EXAMPLE"
      domain_name    = "d123example.cloudfront.net"
      hosted_zone_id = "Z2FDTNDATAQYW2"
    }
  }
}

mock_provider "aws" {
  alias = "dns"
  mock_data "aws_route53_zone" {
    defaults = {
      name = "example.com."
    }
  }
}

variables {
  account           = "333333333333"
  region            = "us-west-2"
  provision_role    = "arn:aws:iam::333333333333:role/site-provision"
  dns_account       = "111111111111"
  dns_role          = "arn:aws:iam::111111111111:role/site-dns"
  session           = "jaws-00000000000000000000000000000000"
  name              = "example-docs-web"
  binding           = "00000000000000000000000000000000"
  publisher_role    = "arn:aws:iam::333333333333:role/docs-publisher"
  recovery_role     = "arn:aws:iam::333333333333:role/docs-recovery"
  prefix            = "site/"
  hostname          = "docs.example.com"
  zone_id           = "Z123EXAMPLE"
  certificate       = "arn:aws:acm:us-east-1:333333333333:certificate/11111111-2222-3333-4444-555555555555"
  error_page        = "404.html"
  ownership_bucket  = "example-docs-web"
  ownership_key     = "jaws-state/ownership.json"
  publish_ready     = false
  adopting          = false
  bucket_tags       = { JAWSBinding = "00000000000000000000000000000000" }
  distribution_tags = { JAWSBinding = "00000000000000000000000000000000" }
  oac_name          = "jaws-site-00000000000000000000000000000000"
  function_name     = "jaws-index-00000000000000000000000000000000"
}

run "site_before_publisher" {
  command = plan

  assert {
    condition     = length(aws_iam_role_policy.publisher) == 0
    error_message = "Publisher permissions must be absent while the origin, edge and DNS are established."
  }

  assert {
    condition     = aws_s3_bucket_versioning.origin.versioning_configuration[0].status == "Enabled" && aws_s3_bucket_ownership_controls.origin.rule[0].object_ownership == "BucketOwnerEnforced"
    error_message = "The origin requires versioned objects and enforced ownership."
  }

  assert {
    condition     = aws_s3_bucket_public_access_block.origin.block_public_policy && aws_s3_bucket_public_access_block.origin.restrict_public_buckets && aws_s3_bucket_public_access_block.origin.ignore_public_acls && aws_s3_bucket_public_access_block.origin.block_public_acls
    error_message = "All origin bucket public access settings must be blocked."
  }

  assert {
    condition     = aws_cloudfront_origin_access_control.site.signing_behavior == "always" && aws_cloudfront_distribution.site.default_cache_behavior[0].viewer_protocol_policy == "redirect-to-https" && aws_cloudfront_distribution.site.viewer_certificate[0].acm_certificate_arn == var.certificate
    error_message = "Origin requests must be signed and viewers must use HTTPS with the approved certificate."
  }

  assert {
    condition = one([for statement in jsondecode(aws_s3_bucket_policy.origin.policy).Statement : statement if statement.Sid == "CloudFrontOrigin"]) == {
      Sid       = "CloudFrontOrigin"
      Effect    = "Allow"
      Principal = { Service = "cloudfront.amazonaws.com" }
      Action    = "s3:GetObject"
      Resource  = "arn:aws:s3:::example-docs-web/site/*"
      Condition = { StringEquals = { "AWS:SourceArn" = "arn:aws:cloudfront::333333333333:distribution/E123EXAMPLE" } }
    }
    error_message = "Only the exact distribution can read the content prefix through CloudFront."
  }

  assert {
    condition     = alltrue([for record in aws_route53_record.site : !record.allow_overwrite])
    error_message = "Create must reject an existing DNS alias."
  }
}

run "publish_policy_uses_dedicated_role" {
  command = plan

  variables {
    publish_ready = true
  }

  assert {
    condition     = aws_iam_role_policy.publisher[0].role == "docs-publisher"
    error_message = "Publisher permissions must be installed on the dedicated role."
  }
}

run "composed_origin_reserves_public_subtree" {
  command = plan

  variables {
    standalone_role   = "arn:aws:iam::333333333333:role/docs-private-data"
    standalone_prefix = "assets/"
    prefix            = "assets/web/"
  }

  assert {
    condition = one([
      for statement in jsondecode(aws_s3_bucket_policy.origin.policy).Statement : statement
      if statement.Sid == "ReservePublicContentForPublisher"
      ]) == {
      Sid       = "ReservePublicContentForPublisher"
      Effect    = "Deny"
      Principal = { AWS = var.standalone_role }
      Action    = "s3:PutObject"
      Resource  = "arn:aws:s3:::example-docs-web/assets/web/*"
    }
    error_message = "The standalone bucket role cannot write into the site publisher's reserved subtree."
  }

  assert {
    condition = one([
      for statement in jsondecode(aws_s3_bucket_policy.origin.policy).Statement : statement
      if statement.Sid == "StandaloneObjects"
    ]).Resource == "arn:aws:s3:::example-docs-web/assets/*"
    error_message = "Transfer must preserve the standalone role's original private data scope."
  }
}
