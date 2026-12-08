mock_provider "aws" {
  mock_data "aws_caller_identity" {
    defaults = { account_id = "000000000000" }
  }
  mock_data "aws_region" {
    defaults = { region = "us-east-1" }
  }
  mock_resource "aws_iam_role" {
    defaults = { arn = "arn:aws:iam::000000000000:role/fixture", unique_id = "AROAABCDEFGHIJKLMN34" }
  }
  mock_resource "aws_lambda_function" {
    defaults = {
      arn        = "arn:aws:lambda:us-east-1:000000000000:function:fixture"
      invoke_arn = "arn:aws:apigateway:us-east-1:lambda:path/2015-03-31/functions/arn:aws:lambda:us-east-1:000000000000:function:fixture/invocations"
    }
  }
  mock_resource "aws_api_gateway_rest_api" {
    defaults = { execution_arn = "arn:aws:execute-api:us-east-1:000000000000:fixture" }
  }
  mock_resource "aws_ecs_cluster" {
    defaults = { arn = "arn:aws:ecs:us-east-1:000000000000:cluster/fixture" }
  }
  mock_resource "aws_ecs_task_definition" {
    defaults = { arn = "arn:aws:ecs:us-east-1:000000000000:task-definition/fixture:1" }
  }
  mock_resource "aws_service_discovery_service" {
    defaults = { arn = "arn:aws:servicediscovery:us-east-1:000000000000:service/srv-fixture" }
  }
}

variables {
  installation = "synthetic-tooling"
  images = {
    beacon   = "000000000000.dkr.ecr.us-east-1.amazonaws.com/beacon@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
    postgres = "000000000000.dkr.ecr.us-east-1.amazonaws.com/postgres@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
    worker   = "000000000000.dkr.ecr.us-east-1.amazonaws.com/worker@sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
  }
  network = {
    vpc_id                 = "vpc-0123456789abcdef0"
    subnets                = ["subnet-0123456789abcdef0"]
    egress_security_group  = "sg-0123456789abcdef0"
    api_endpoint           = "vpce-0123456789abcdef0"
    discovery_namespace_id = "ns-0123456789abcdef0"
    discovery_domain       = "tooling.example.internal"
  }
  storage = {
    filesystem_arn     = "arn:aws:s3files:us-east-1:000000000000:file-system/fs-0123456789abcdef0"
    access_point_arn   = "arn:aws:s3files:us-east-1:000000000000:file-system/fs-0123456789abcdef0/access-point/fsap-0123456789abcdef0"
    postgres_system_id = "6821965899582659734"
    linked_bucket      = "fixture-linked"
    fence_bucket       = "fixture-fence"
    backup_bucket      = "fixture-backup"
  }
  secrets = {
    database_url_arn  = "arn:aws:secretsmanager:us-east-1:000000000000:secret:fixture-db-123456"
    server_pem_arn    = "arn:aws:secretsmanager:us-east-1:000000000000:secret:fixture-server-123456"
    proxy_secret_arn  = "arn:aws:secretsmanager:us-east-1:000000000000:secret:fixture-proxy-123456"
    proxy_ca_pem      = "fixture-ca"
    proxy_fingerprint = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
  }
  proxy_package = {
    bucket        = "fixture-artifacts"
    key           = "beacon/proxy.zip"
    version       = "fixture-version"
    sha256_base64 = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
  }
  projects = {
    orchard = {
      operators = {
        AROAABCDEFGHIJKLMN12 = {
          arn   = "arn:aws:iam::000000000000:role/fixture-operator"
          roles = ["submitter", "reader", "canceller"]
        }
      }
    }
  }
}

run "private_paused_defaults" {
  command = plan

  assert {
    condition = (
      aws_ecs_service.beacon.desired_count == 0 && aws_ecs_service.beacon.deployment_maximum_percent == 100 &&
      aws_lambda_function.worker["orchard"].reserved_concurrent_executions == 0 &&
      !aws_ecs_service.beacon.network_configuration[0].assign_public_ip
    )
    error_message = "The default must start no ECS task and allow zero Worker concurrency."
  }
  assert {
    condition = (
      toset(one(aws_api_gateway_rest_api.beacon.endpoint_configuration).types) == toset(["PRIVATE"]) &&
      alltrue([for route in aws_api_gateway_method.iam : route.authorization == "AWS_IAM"]) &&
      one(one(aws_ecs_task_definition.beacon.volume).s3files_volume_configuration).access_point_arn == var.storage.access_point_arn
    )
    error_message = "The API must be private and require IAM, and the task must use the bound retained access point."
  }
}

run "reject_more_than_one_task" {
  command = plan
  variables { runtime_count = 2 }
  expect_failures = [var.runtime_count]
}
