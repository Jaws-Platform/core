data "aws_caller_identity" "current" {}
data "aws_region" "current" {}

locals {
  account     = data.aws_caller_identity.current.account_id
  region      = data.aws_region.current.region
  stage       = "control"
  methods     = toset(["GET", "POST"])
  operators   = distinct(flatten([for project in values(var.projects) : [for operator in values(project.operators) : operator.arn]]))
  api_clients = concat(local.operators, [for worker in aws_iam_role.worker : worker.arn])
  worker_routes = {
    for project in keys(var.projects) : project => "${aws_api_gateway_rest_api.beacon.execution_arn}/${local.stage}/GET/v1/projects/${project}/operations/*"
  }
  grants = {
    for project, config in var.projects : project => merge(
      { for id, operator in config.operators : id => sort(tolist(operator.roles)) },
      { (aws_iam_role.worker[project].unique_id) = ["worker"] },
    )
  }
  lambda_trust = jsonencode({
    Version   = "2012-10-17"
    Statement = [{ Effect = "Allow", Action = "sts:AssumeRole", Principal = { Service = "lambda.amazonaws.com" } }]
  })
  vpc_permissions = ["ec2:CreateNetworkInterface", "ec2:DescribeNetworkInterfaces", "ec2:DescribeSubnets",
  "ec2:DeleteNetworkInterface", "ec2:AssignPrivateIpAddresses", "ec2:UnassignPrivateIpAddresses"]
}

resource "aws_api_gateway_rest_api" "beacon" {
  name = "${var.installation}-beacon"
  endpoint_configuration {
    types            = ["PRIVATE"]
    vpc_endpoint_ids = [var.network.api_endpoint]
  }
}

resource "aws_api_gateway_rest_api_policy" "private" {
  rest_api_id = aws_api_gateway_rest_api.beacon.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = concat([
      { Effect = "Deny", Principal = "*", Action = "execute-api:Invoke", Resource = "execute-api:/*",
      Condition = { StringNotEquals = { "aws:SourceVpce" = var.network.api_endpoint } } },
      { Effect = "Deny", Principal = "*", Action = "execute-api:Invoke", Resource = "execute-api:/*",
      Condition = { ArnNotEquals = { "aws:PrincipalArn" = local.api_clients } } },
      { Effect = "Allow", Principal = { AWS = local.operators }, Action = "execute-api:Invoke", Resource = "execute-api:/*" },
      ], [for project, role in aws_iam_role.worker : {
        Effect = "Allow", Principal = { AWS = role.arn }, Action = "execute-api:Invoke", Resource = local.worker_routes[project]
    }])
  })
}

resource "aws_api_gateway_resource" "proxy" {
  rest_api_id = aws_api_gateway_rest_api.beacon.id
  parent_id   = aws_api_gateway_rest_api.beacon.root_resource_id
  path_part   = "{proxy+}"
}

resource "aws_api_gateway_method" "iam" {
  for_each      = local.methods
  rest_api_id   = aws_api_gateway_rest_api.beacon.id
  resource_id   = aws_api_gateway_resource.proxy.id
  http_method   = each.key
  authorization = "AWS_IAM"
}

resource "aws_api_gateway_integration" "proxy" {
  for_each                = aws_api_gateway_method.iam
  rest_api_id             = each.value.rest_api_id
  resource_id             = each.value.resource_id
  http_method             = each.value.http_method
  integration_http_method = "POST"
  type                    = "AWS_PROXY"
  uri                     = aws_lambda_function.proxy.invoke_arn
}

resource "aws_lambda_permission" "gateway" {
  for_each       = local.methods
  statement_id   = "BeaconPrivateAPI${each.key}"
  action         = "lambda:InvokeFunction"
  function_name  = aws_lambda_function.proxy.function_name
  principal      = "apigateway.amazonaws.com"
  source_account = local.account
  source_arn     = "${aws_api_gateway_rest_api.beacon.execution_arn}/${local.stage}/${each.key}/v1/projects/*"
}

resource "aws_api_gateway_deployment" "beacon" {
  rest_api_id = aws_api_gateway_rest_api.beacon.id
  triggers = {
    configuration = sha256(jsonencode({
      routes = aws_api_gateway_integration.proxy
      policy = aws_api_gateway_rest_api_policy.private.policy
    }))
  }
  lifecycle { create_before_destroy = true }
}

resource "aws_api_gateway_stage" "beacon" {
  rest_api_id   = aws_api_gateway_rest_api.beacon.id
  stage_name    = local.stage
  deployment_id = aws_api_gateway_deployment.beacon.id
}

resource "aws_security_group" "proxy" {
  name   = "${var.installation}-beacon-origin-client"
  vpc_id = var.network.vpc_id
}

resource "aws_security_group" "origin" {
  name   = "${var.installation}-beacon-origin"
  vpc_id = var.network.vpc_id
}

resource "aws_vpc_security_group_ingress_rule" "origin" {
  security_group_id            = aws_security_group.origin.id
  referenced_security_group_id = aws_security_group.proxy.id
  ip_protocol                  = "tcp"
  from_port                    = 8443
  to_port                      = 8443
}

resource "aws_vpc_security_group_egress_rule" "proxy_origin" {
  security_group_id            = aws_security_group.proxy.id
  referenced_security_group_id = aws_security_group.origin.id
  ip_protocol                  = "tcp"
  from_port                    = 8443
  to_port                      = 8443
}

resource "aws_iam_role" "proxy" {
  name               = "${var.installation}-beacon-proxy"
  assume_role_policy = local.lambda_trust
}

resource "aws_cloudwatch_log_group" "proxy" {
  name              = "/aws/lambda/${var.installation}-beacon-proxy"
  retention_in_days = 14
}

resource "aws_iam_role_policy" "proxy" {
  role = aws_iam_role.proxy.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      { Effect = "Allow", Action = "secretsmanager:GetSecretValue", Resource = var.secrets.proxy_secret_arn },
      { Effect = "Allow", Action = local.vpc_permissions, Resource = "*" },
      { Effect = "Allow", Action = ["logs:CreateLogStream", "logs:PutLogEvents"], Resource = "${aws_cloudwatch_log_group.proxy.arn}:*" },
    ]
  })
}

resource "aws_lambda_function" "proxy" {
  function_name     = "${var.installation}-beacon-proxy"
  role              = aws_iam_role.proxy.arn
  runtime           = "python3.12"
  handler           = "proxy.handler"
  memory_size       = 128
  timeout           = 12
  s3_bucket         = var.proxy_package.bucket
  s3_key            = var.proxy_package.key
  s3_object_version = var.proxy_package.version
  source_code_hash  = var.proxy_package.sha256_base64
  vpc_config {
    subnet_ids         = var.network.subnets
    security_group_ids = [aws_security_group.proxy.id, var.network.egress_security_group]
  }
  environment {
    variables = {
      API_ID           = aws_api_gateway_rest_api.beacon.id
      API_STAGE        = local.stage
      API_ENDPOINT     = var.network.api_endpoint
      BEACON_HOST      = "${aws_service_discovery_service.beacon.name}.${var.network.discovery_domain}"
      PROXY_TLS_SECRET = var.secrets.proxy_secret_arn
    }
  }
  depends_on = [aws_iam_role_policy.proxy]
}

resource "aws_iam_role" "worker" {
  for_each           = var.projects
  name               = "${var.installation}-worker-${substr(sha256(each.key), 0, 12)}"
  assume_role_policy = local.lambda_trust
}

resource "aws_cloudwatch_log_group" "worker" {
  for_each          = var.projects
  name              = "/aws/lambda/${aws_iam_role.worker[each.key].name}"
  retention_in_days = 14
}

resource "aws_iam_role_policy" "worker" {
  for_each = var.projects
  role     = aws_iam_role.worker[each.key].id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      { Effect = "Allow", Action = "execute-api:Invoke", Resource = local.worker_routes[each.key] },
      { Effect = "Deny", Action = "execute-api:Invoke", NotResource = local.worker_routes[each.key] },
      { Effect = "Deny", Action = "lambda:InvokeFunction", Resource = aws_lambda_function.proxy.arn },
      { Effect = "Allow", Action = local.vpc_permissions, Resource = "*" },
      { Effect = "Allow", Action = ["logs:CreateLogStream", "logs:PutLogEvents"], Resource = "${aws_cloudwatch_log_group.worker[each.key].arn}:*" },
    ]
  })
}

resource "aws_lambda_function" "worker" {
  for_each                       = var.projects
  function_name                  = aws_iam_role.worker[each.key].name
  role                           = aws_iam_role.worker[each.key].arn
  package_type                   = "Image"
  image_uri                      = var.images.worker
  architectures                  = ["arm64"]
  memory_size                    = 128
  timeout                        = 12
  reserved_concurrent_executions = 0
  vpc_config {
    subnet_ids         = var.network.subnets
    security_group_ids = [var.network.egress_security_group]
  }
  environment {
    variables = {
      JAWS_WORKER_MODE        = "private-api-paused"
      BEACON_DISPATCH_ENABLED = "false"
      PROJECT                 = each.key
      BEACON_URL              = aws_api_gateway_stage.beacon.invoke_url
    }
  }
  depends_on = [aws_iam_role_policy.worker]
}

output "beacon_url" {
  value = aws_api_gateway_stage.beacon.invoke_url
}
