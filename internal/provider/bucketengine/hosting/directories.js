// S3 REST origins serve objects by exact key. Rewrite directory requests to
// the index document, including extensionless paths without a trailing slash.
function handler(event) {
  var request = event.request;
  var uri = request.uri;
  if (uri.endsWith('/')) {
    request.uri = uri + 'index.html';
  } else if (!uri.substring(uri.lastIndexOf('/') + 1).includes('.')) {
    request.uri = uri + '/index.html';
  }
  return request;
}
