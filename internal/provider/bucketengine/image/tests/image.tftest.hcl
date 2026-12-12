mock_provider "aws" {
  mock_data "aws_iam_openid_connect_provider" {
    defaults = {
      arn = "arn:aws:iam::333333333333:oidc-provider/token.actions.githubusercontent.com"
    }
  }
  mock_resource "aws_ecr_repository" {
    defaults = {
      arn            = "arn:aws:ecr:us-west-2:333333333333:repository/gateway-builds"
      repository_url = "333333333333.dkr.ecr.us-west-2.amazonaws.com/gateway-builds"
    }
  }
  mock_resource "aws_ecrpublic_repository" {
    defaults = {
      arn            = "arn:aws:ecr-public::333333333333:repository/gateway"
      repository_uri = "public.ecr.aws/example/gateway"
    }
  }
  mock_resource "aws_iam_role" {
    defaults = {
      arn = "arn:aws:iam::333333333333:role/jaws-publish-gateway-publish"
    }
  }
}

variables {
  account        = "333333333333"
  region         = "us-west-2"
  provision_role = "arn:aws:iam::333333333333:role/image-provision"
  session        = "jaws-00000000000000000000000000000000"
  binding        = "00000000000000000000000000000000"
  name           = "gateway-builds"
  kind           = "private"
}

run "private_repository_keeps_every_image_by_default" {
  command = plan

  assert {
    condition     = aws_ecr_repository.private[0].image_tag_mutability == "IMMUTABLE" && !aws_ecr_repository.private[0].force_delete
    error_message = "A private repository has immutable tags and is never force-deleted."
  }
  assert {
    condition     = length(aws_ecr_lifecycle_policy.keep) + length(aws_ecrpublic_repository.public) + length(aws_iam_role.publisher) == 0
    error_message = "A private repository without keep_images creates nothing else."
  }
}

run "private_repository_prunes" {
  command = plan
  variables {
    keep_images = 20
  }

  assert {
    condition     = jsondecode(aws_ecr_lifecycle_policy.keep[0].policy).rules[0].selection.countNumber == 20
    error_message = "keep_images sets the number of images the lifecycle policy keeps."
  }
}

run "public_repository" {
  command = plan
  variables {
    kind   = "public"
    region = "us-east-1"
    name   = "gateway"
  }

  assert {
    condition     = aws_ecrpublic_repository.public[0].repository_name == "gateway" && length(aws_ecr_repository.private) == 0
    error_message = "A public repository creates only the ECR Public repository."
  }
}

run "public_repository_outside_us_east_1" {
  command = plan
  variables {
    kind = "public"
    name = "gateway"
  }
  expect_failures = [aws_ecrpublic_repository.public]
}

run "publisher" {
  command = plan
  variables {
    kind                 = "publisher"
    name                 = "jaws-publish-gateway-publish"
    subject              = "repo:example@1/gateway@2:environment:publish"
    private_repositories = ["arn:aws:ecr:us-west-2:333333333333:repository/gateway-builds"]
    public_repositories  = ["arn:aws:ecr-public::333333333333:repository/gateway"]
  }

  assert {
    condition     = jsondecode(aws_iam_role.publisher[0].assume_role_policy).Statement[0].Condition.StringEquals["token.actions.githubusercontent.com:sub"] == "repo:example@1/gateway@2:environment:publish"
    error_message = "The role trusts exactly the enrolled repository in its GitHub environment."
  }
  assert {
    condition     = length(jsondecode(aws_iam_role_policy.push[0].policy).Statement) == 4 && jsondecode(aws_iam_role_policy.push[0].policy).Statement[3].Resource == ["arn:aws:ecr-public::333333333333:repository/gateway"]
    error_message = "Push is scoped to the named private and public repositories."
  }
  assert {
    condition     = length(aws_ecr_repository.private) + length(aws_ecrpublic_repository.public) == 0
    error_message = "A publisher creates no repository."
  }
}

run "publisher_rejects_a_wildcard_subject" {
  command = plan
  variables {
    kind                = "publisher"
    name                = "jaws-publish-gateway-publish"
    subject             = "repo:example/*:environment:publish"
    public_repositories = ["arn:aws:ecr-public::333333333333:repository/gateway"]
  }
  expect_failures = [aws_iam_role.publisher]
}
