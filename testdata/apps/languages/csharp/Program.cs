var client = new HttpClient();
var app = WebApplication.Create(args);

app.MapGet("/health", () => Results.Ok());
app.MapGet("/call", async () =>
{
    var response = await client.PostAsJsonAsync("https://api.payments.test/v1/charges", new { amount = 100 });
    var body = await response.Content.ReadAsStringAsync();
    return Results.Content(body, "application/json", statusCode: (int)response.StatusCode);
});

app.Run("http://0.0.0.0:8080");
