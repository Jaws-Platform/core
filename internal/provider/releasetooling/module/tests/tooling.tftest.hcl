mock_provider "aws" {
  mock_resource "aws_iam_role" { defaults = { arn = "arn:aws:iam::111122223333:role/mock" } }
  mock_resource "aws_ecs_cluster" { defaults = { arn = "arn:aws:ecs:us-west-2:111122223333:cluster/control" } }
  mock_resource "aws_ecs_task_definition" { defaults = { arn = "arn:aws:ecs:us-west-2:111122223333:task-definition/scheduler:1" } }
  mock_data "aws_partition" { defaults = { partition = "aws" } }
  mock_data "aws_subnet" { defaults = { vpc_id = "vpc-11111111111111111" } }
  mock_data "aws_security_group" { defaults = { vpc_id = "vpc-11111111111111111" } }
}

variables {
  tooling_account          = "111122223333"
  region                   = "us-west-2"
  subnet_ids               = ["subnet-11111111111111111", "subnet-22222222222222222"]
  security_group_ids       = ["sg-11111111111111111"]
  cluster_name             = "control"
  service_name             = "scheduler"
  table_name               = "release-records"
  task_execution_role_name = "pull-artifacts"
  beacon_role_name         = "schedule-releases"
  beacon_image             = "444455556666.dkr.ecr.us-east-1.amazonaws.com/product/beacon@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
  worker_image             = "444455556666.dkr.ecr.us-west-2.amazonaws.com/product/worker@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
  projects = {
    forecast = { function_name = "processor-a", role_name = "state-reader-a" }
    reports  = { function_name = "processor-b", role_name = "state-reader-b" }
  }
}

run "private_tooling_in_distinct_roles" {
  command = plan
  assert {
    condition = (
      aws_ecs_service.beacon.launch_type == "FARGATE" && aws_ecs_service.beacon.desired_count == 1 &&
      aws_ecs_service.beacon.wait_for_steady_state &&
      !aws_ecs_service.beacon.network_configuration[0].assign_public_ip &&
      aws_ecs_service.beacon.network_configuration[0].subnets == toset(var.subnet_ids) &&
      aws_ecs_service.beacon.network_configuration[0].security_groups == toset(var.security_group_ids) &&
      jsondecode(aws_ecs_task_definition.beacon.container_definitions)[0].image == var.beacon_image
    )
    error_message = "Beacon must use the approved image and private Fargate networking and wait for ECS steady state."
  }
  assert {
    condition = (
      aws_dynamodb_table.releases.billing_mode == "PAY_PER_REQUEST" &&
      aws_dynamodb_table.releases.point_in_time_recovery[0].enabled &&
      aws_dynamodb_table.releases.deletion_protection_enabled &&
      aws_dynamodb_table.releases.hash_key == "project" && aws_dynamodb_table.releases.range_key == "release_id"
    )
    error_message = "Release records must be retained and recoverable by project."
  }
  assert {
    condition = (
      keys(aws_lambda_function.worker) == keys(var.projects) &&
      alltrue([for project, fn in aws_lambda_function.worker :
        fn.function_name == var.projects[project].function_name && fn.package_type == "Image" &&
        fn.image_uri == var.worker_image && aws_iam_role.worker[project].name == var.projects[project].role_name
      ]) &&
      aws_iam_role.task_execution.name == var.task_execution_role_name && aws_iam_role.beacon.name == var.beacon_role_name
    )
    error_message = "Every enrolled release project must have one owner-named worker and distinct role."
  }
  assert {
    condition = (
      length(jsondecode(aws_iam_role_policy.schedule.policy).Statement) == 2 &&
      jsondecode(aws_iam_role_policy.schedule.policy).Statement[0].Action == "dynamodb:Query" &&
      jsondecode(aws_iam_role_policy.schedule.policy).Statement[0].Resource == "arn:aws:dynamodb:us-west-2:111122223333:table/release-records" &&
      toset(jsondecode(aws_iam_role_policy.schedule.policy).Statement[0].Condition["ForAllValues:StringEquals"]["dynamodb:LeadingKeys"]) == toset(keys(var.projects)) &&
      jsondecode(aws_iam_role_policy.schedule.policy).Statement[1].Action == "lambda:InvokeFunction" &&
      toset(jsondecode(aws_iam_role_policy.schedule.policy).Statement[1].Resource) == toset([
        "arn:aws:lambda:us-west-2:111122223333:function:processor-a", "arn:aws:lambda:us-west-2:111122223333:function:processor-b"
      ])
    )
    error_message = "Beacon may query enrolled projects and invoke their exact functions."
  }
  assert {
    condition = alltrue([for project, policy in aws_iam_role_policy.worker_state :
      length(jsondecode(policy.policy).Statement) == 1 &&
      toset(jsondecode(policy.policy).Statement[0].Action) == toset(["dynamodb:Query", "dynamodb:GetItem"]) &&
      jsondecode(policy.policy).Statement[0].Resource == "arn:aws:dynamodb:us-west-2:111122223333:table/release-records" &&
      toset(jsondecode(policy.policy).Statement[0].Condition["ForAllValues:StringEquals"]["dynamodb:LeadingKeys"]) == toset([project])
    ])
    error_message = "Each worker must be restricted to reads of its own partition and have no target role."
  }
  assert {
    condition = (
      length(aws_iam_role_policy.image_pull) == 1 &&
      jsondecode(aws_iam_role_policy.image_pull[0].policy).Statement[0].Action == "ecr:GetAuthorizationToken" &&
      jsondecode(aws_iam_role_policy.image_pull[0].policy).Statement[1].Resource == "arn:aws:ecr:us-east-1:444455556666:repository/product/beacon"
    )
    error_message = "The ECS task execution role must pull the exact operator-selected repository."
  }
}

run "public_beacon_uses_anonymous_digest_pull" {
  command = plan
  variables {
    beacon_image = "public.ecr.aws/example-vendor/platform/beacon@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
  }
  assert {
    condition = (
      jsondecode(aws_ecs_task_definition.beacon.container_definitions)[0].image == var.beacon_image &&
      try(jsondecode(aws_ecs_task_definition.beacon.container_definitions)[0].repositoryCredentials, null) == null &&
      length(aws_iam_role_policy.image_pull) == 0 &&
      !aws_ecs_service.beacon.network_configuration[0].assign_public_ip
    )
    error_message = "Fargate must pull the selected public Beacon digest anonymously from a private task network."
  }
}

run "reject_public_worker_image" {
  command = plan
  variables {
    worker_image = "public.ecr.aws/example-vendor/platform/worker@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
  }
  expect_failures = [var.worker_image]
}

run "wrong_worker_image_region" {
  command = plan
  variables {
    worker_image = "444455556666.dkr.ecr.us-east-1.amazonaws.com/product/worker@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
  }
  expect_failures = [aws_lambda_function.worker]
}

run "reject_mutable_image_tag" {
  command = plan
  variables {
    beacon_image = "444455556666.dkr.ecr.us-east-1.amazonaws.com/product/beacon:latest"
  }
  expect_failures = [var.beacon_image]
}

run "reject_mutable_public_image_tag" {
  command = plan
  variables {
    beacon_image = "public.ecr.aws/example-vendor/platform/beacon:latest"
  }
  expect_failures = [var.beacon_image]
}

run "reject_overlapping_runtime_roles" {
  command = plan
  variables {
    beacon_role_name = "STATE-READER-A"
  }
  expect_failures = [aws_ecs_cluster.tooling]
}

run "reject_empty_enrollment" {
  command = plan
  variables { projects = {} }
  expect_failures = [var.projects]
}

run "reject_mixed_vpcs" {
  command = plan
  override_data {
    target = data.aws_security_group.selected["sg-11111111111111111"]
    values = { vpc_id = "vpc-22222222222222222" }
  }
  expect_failures = [aws_ecs_service.beacon]
}

run "reject_oversize_scheduler_policy" {
  command = plan
  variables {
    projects = {
      for n in range(6) : format("%s-%d", join("", [for _ in range(950) : "aa"]), n) => {
        function_name = format("processor-%d", n)
        role_name     = format("state-reader-%d", n)
      }
    }
  }
  expect_failures = [aws_iam_role_policy.schedule]
}

run "reject_oversize_project_key" {
  command = plan
  variables {
    projects = {
      (join("", [for _ in range(683) : "aaa"])) = { function_name = "processor", role_name = "state-reader" }
    }
  }
  expect_failures = [var.projects]
}

run "reject_unqualified_registry_partition" {
  command = plan
  variables {
    beacon_image = "444455556666.dkr.ecr.cn-north-1.amazonaws.com.cn/product/beacon@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
  }
  expect_failures = [var.beacon_image]
}
